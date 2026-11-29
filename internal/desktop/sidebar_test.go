package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDetectAndPushToDesktopSidebar(t *testing.T) {
	tmp := t.TempDir()

	// Create mock claude-code-sessions with two accounts
	root := filepath.Join(tmp, "claude-code-sessions")
	wsOld := filepath.Join(root, "acc-old", "org-old")
	wsNew := filepath.Join(root, "acc-new", "org-new")
	if err := os.MkdirAll(wsOld, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(wsNew, 0o755); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().Add(-48 * time.Hour).UnixMilli()
	newTime := time.Now().Add(-5 * time.Minute).UnixMilli()
	_ = os.WriteFile(filepath.Join(wsOld, "local_111.json"), []byte(`{"title":"Old Session","lastActivityAt":`+jsonNum(oldTime)+`}`), 0o600)
	_ = os.WriteFile(filepath.Join(wsNew, "local_222.json"), []byte(`{"title":"Recent New Account Session","lastActivityAt":`+jsonNum(newTime)+`}`), 0o600)

	detected := DetectWorkspacesInRoot(root)
	if len(detected) != 2 {
		t.Fatalf("expected 2 workspaces, got %d", len(detected))
	}
	if !detected[0].IsMostRecent || detected[0].AccountUUID != "acc-new" {
		t.Fatalf("expected acc-new to be most recent, got %+v", detected[0])
	}

	// Create mock source .jsonl with thinking signature
	srcJSONL := filepath.Join(tmp, "old-sid.jsonl")
	sample := strings.Join([]string{
		`{"type":"user","sessionId":"old-sid","uuid":"u1","cwd":"/Users/demo/app","timestamp":"2026-11-24T10:00:00Z","message":{"role":"user","content":"Fix bug"}}`,
		`{"type":"assistant","sessionId":"old-sid","uuid":"a1","parentUuid":"u1","cwd":"/Users/demo/app","timestamp":"2026-11-24T10:00:05Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"secret","signature":"SIG_OLD"},{"type":"text","text":"Fixed."}]}}`,
	}, "\n") + "\n"
	if err := os.WriteFile(srcJSONL, []byte(sample), 0o600); err != nil {
		t.Fatal(err)
	}

	targetCfg := filepath.Join(tmp, "claude-cfg")
	res, err := PushToDesktopSidebar(PushOptions{
		SourceFilePath:  srcJSONL,
		WorkspaceDir:    wsNew,
		TargetConfigDir: targetCfg,
		TargetCwd:       "/Users/demo/app",
		Title:           "Transferred Fix",
	})
	if err != nil {
		t.Fatalf("PushToDesktopSidebar failed: %v", err)
	}

	// Verify sidebar index JSON points to clean cliSessionId & tracks csbSourceSessionId
	rawIdx, err := os.ReadFile(res.SidebarIndexPath)
	if err != nil {
		t.Fatal(err)
	}
	var idxMap map[string]any
	if err := json.Unmarshal(rawIdx, &idxMap); err != nil {
		t.Fatal(err)
	}
	if idxMap["cliSessionId"] != res.CLISessionID {
		t.Fatalf("cliSessionId mismatch: %v != %s", idxMap["cliSessionId"], res.CLISessionID)
	}
	if idxMap["csbSourceSessionId"] != "old-sid" {
		t.Fatalf("csbSourceSessionId mismatch: %v", idxMap["csbSourceSessionId"])
	}
	if idxMap["lastAssistantCliSessionId"] != res.CLISessionID {
		t.Fatalf("lastAssistantCliSessionId mismatch: %v != %s", idxMap["lastAssistantCliSessionId"], res.CLISessionID)
	}
	if idxMap["lastAssistantUuid"] == "" || idxMap["lastAssistantUuid"] != res.ForkResult.LastAssistantUUID {
		t.Fatalf("lastAssistantUuid mismatch: %v != %s", idxMap["lastAssistantUuid"], res.ForkResult.LastAssistantUUID)
	}
	if idxMap["completedTurns"] != float64(1) {
		t.Fatalf("expected completedTurns=1, got %v", idxMap["completedTurns"])
	}
	if fp, ok := idxMap["folderPlace"].(map[string]any); !ok || fp["cwd"] != "/Users/demo/app" {
		t.Fatalf("unexpected folderPlace: %#v", idxMap["folderPlace"])
	}
	if idxMap["turnBoxDeclared"] != true || idxMap["turnBoxMounted"] != true {
		t.Fatalf("expected turnBoxDeclared/turnBoxMounted true")
	}

	// Verify forked .jsonl stripped SIG_OLD and contains lastAssistantUuid
	forkData, err := os.ReadFile(res.ForkResult.OutputPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(forkData), "SIG_OLD") {
		t.Fatalf("forked jsonl leaked thinking signature!")
	}
	if !strings.Contains(string(forkData), res.ForkResult.LastAssistantUUID) {
		t.Fatalf("forked jsonl does not contain lastAssistantUuid %s", res.ForkResult.LastAssistantUUID)
	}
}

func TestDiffAndBatchMigrateWithDeduplication(t *testing.T) {
	tmp := t.TempDir()
	root := filepath.Join(tmp, "claude-code-sessions")
	wsA := filepath.Join(root, "acc-a", "org-a")
	wsB := filepath.Join(root, "acc-b", "org-b")
	projDir := filepath.Join(tmp, "claude-cfg", "projects", "-Users-demo-shop")
	for _, d := range []string{wsA, wsB, projDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	makeSession := func(sid, title string) string {
		p := filepath.Join(projDir, sid+".jsonl")
		lines := strings.Join([]string{
			`{"type":"user","sessionId":"` + sid + `","uuid":"u1","cwd":"/Users/demo/shop","timestamp":"2026-11-28T10:00:00Z","message":{"role":"user","content":"Task: ` + title + `"}}`,
			`{"type":"assistant","sessionId":"` + sid + `","uuid":"a1","parentUuid":"u1","cwd":"/Users/demo/shop","timestamp":"2026-11-28T10:00:05Z","message":{"role":"assistant","content":[{"type":"thinking","thinking":"plan","signature":"SIG_` + sid + `"},{"type":"text","text":"Done ` + title + `"}]}}`,
		}, "\n") + "\n"
		if err := os.WriteFile(p, []byte(lines), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	p1 := makeSession("sid-1", "Payment Webhook Fix")
	p2 := makeSession("sid-2", "Database Pool Tuning")
	p3 := makeSession("sid-3", "Already In Account B")

	// Account A has all 3 sessions; Account B already has sid-3 (same title+cwd)
	now := time.Now().UnixMilli()
	_ = os.WriteFile(filepath.Join(wsA, "local_a1.json"), []byte(`{"sessionId":"local_a1","cliSessionId":"sid-1","cwd":"/Users/demo/shop","title":"Payment Webhook Fix","lastActivityAt":`+jsonNum(now-1000)+`}`), 0o600)
	_ = os.WriteFile(filepath.Join(wsA, "local_a2.json"), []byte(`{"sessionId":"local_a2","cliSessionId":"sid-2","cwd":"/Users/demo/shop","title":"Database Pool Tuning","lastActivityAt":`+jsonNum(now-2000)+`}`), 0o600)
	_ = os.WriteFile(filepath.Join(wsA, "local_a3.json"), []byte(`{"sessionId":"local_a3","cliSessionId":"sid-3","cwd":"/Users/demo/shop","title":"Already In Account B","lastActivityAt":`+jsonNum(now-3000)+`}`), 0o600)

	_ = os.WriteFile(filepath.Join(wsB, "local_b3.json"), []byte(`{"sessionId":"local_b3","cliSessionId":"other-uuid","cwd":"/Users/demo/shop","title":"Already In Account B","lastActivityAt":`+jsonNum(now-500)+`}`), 0o600)

	lookup := map[string]string{"sid-1": p1, "sid-2": p2, "sid-3": p3}

	// 1. Diff should show 2 pending, 1 duplicate
	diff, err := DiffWorkspaces(wsA, wsB, []string{filepath.Join(tmp, "claude-cfg", "projects")}, lookup)
	if err != nil {
		t.Fatalf("DiffWorkspaces failed: %v", err)
	}
	if diff.TotalSource != 3 || diff.PendingCount != 2 || diff.DuplicateCount != 1 {
		t.Fatalf("unexpected diff counts: total=%d pending=%d dup=%d", diff.TotalSource, diff.PendingCount, diff.DuplicateCount)
	}

	// 2. Batch push all 3 with SkipDuplicates=true -> 2 migrated, 1 skipped
	batchRes, err := BatchPushToDesktopSidebar(BatchPushOptions{
		TargetWorkspaceDir: wsB,
		TargetConfigDir:    filepath.Join(tmp, "claude-cfg"),
		SkipDuplicates:     true,
		Items: []BatchPushItem{
			{SourceFilePath: p1, SourceCLISessionID: "sid-1", TargetCwd: "/Users/demo/shop", Title: "Payment Webhook Fix"},
			{SourceFilePath: p2, SourceCLISessionID: "sid-2", TargetCwd: "/Users/demo/shop", Title: "Database Pool Tuning"},
			{SourceFilePath: p3, SourceCLISessionID: "sid-3", TargetCwd: "/Users/demo/shop", Title: "Already In Account B"},
		},
	})
	if err != nil {
		t.Fatalf("BatchPushToDesktopSidebar failed: %v", err)
	}
	if batchRes.MigratedCount != 2 || batchRes.SkippedCount != 1 || batchRes.FailedCount != 0 {
		t.Fatalf("unexpected batch result: %+v", batchRes)
	}
	if batchRes.TotalThinkingDrop != 2 {
		t.Fatalf("expected 2 thinking blocks dropped, got %d", batchRes.TotalThinkingDrop)
	}

	// 3. Re-running Diff now should show 0 pending, 3 duplicates (proves csbSourceSessionId dedupe!)
	diffAfter, err := DiffWorkspaces(wsA, wsB, []string{filepath.Join(tmp, "claude-cfg", "projects")}, lookup)
	if err != nil {
		t.Fatalf("second DiffWorkspaces failed: %v", err)
	}
	if diffAfter.PendingCount != 0 || diffAfter.DuplicateCount != 3 {
		t.Fatalf("expected 0 pending and 3 duplicates after batch migrate, got pending=%d dup=%d", diffAfter.PendingCount, diffAfter.DuplicateCount)
	}
}

func jsonNum(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}
