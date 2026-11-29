package desktop

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"claude-session-bridge/internal/pathmap"
	"claude-session-bridge/internal/sanitizer"
)

// Workspace represents one <account_uuid>/<org_uuid> folder under Claude Desktop's claude-code-sessions.
// Note: We only inspect folder names and local_*.json session titles/timestamps — NEVER cookies or tokens.
type Workspace struct {
	ID           string    `json:"id"` // accountUUID/orgUUID
	AccountUUID  string    `json:"accountUuid"`
	OrgUUID      string    `json:"orgUuid"`
	DirPath      string    `json:"dirPath"`
	SessionCount int       `json:"sessionCount"`
	LatestTitle  string    `json:"latestTitle,omitempty"`
	LastActivity time.Time `json:"lastActivity"`
	IsMostRecent bool      `json:"isMostRecent"`
}

// SidebarSession represents one local_*.json entry inside a Claude Desktop account workspace.
type SidebarSession struct {
	LocalSessionID     string    `json:"localSessionId"`
	CLISessionID       string    `json:"cliSessionId"`
	CSBSourceSessionID string    `json:"csbSourceSessionId,omitempty"`
	IndexPath          string    `json:"indexPath"`
	JSONLPath          string    `json:"jsonlPath,omitempty"`
	JSONLExists        bool      `json:"jsonlExists"`
	Title              string    `json:"title"`
	Cwd                string    `json:"cwd"`
	ProjectName        string    `json:"projectName"`
	Model              string    `json:"model,omitempty"`
	CompletedTurns     int       `json:"completedTurns"`
	IsArchived         bool      `json:"isArchived"`
	LastActivity       time.Time `json:"lastActivity"`
	AlreadyInTarget    bool      `json:"alreadyInTarget"`
	DuplicateReason    string    `json:"duplicateReason,omitempty"`
}

// DiffResult compares Source Workspace A against Target Workspace B for batch migration.
type DiffResult struct {
	SourceWorkspace  Workspace        `json:"sourceWorkspace"`
	TargetWorkspace  Workspace        `json:"targetWorkspace"`
	TotalSource      int              `json:"totalSource"`
	PendingCount     int              `json:"pendingCount"`
	DuplicateCount   int              `json:"duplicateCount"`
	MissingFileCount int              `json:"missingFileCount"`
	DesktopRunning   bool             `json:"desktopRunning"`
	Items            []SidebarSession `json:"items"`
}

// PushOptions configures pushing a sanitized session into Claude Desktop's Code sidebar.
type PushOptions struct {
	SourceFilePath     string `json:"sourceFilePath"`
	SourceCLISessionID string `json:"sourceCliSessionId,omitempty"` // Original session UUID for deduplication tracking
	WorkspaceDir       string `json:"workspaceDir"`                 // Target claude-code-sessions/<account>/<org> directory
	TargetConfigDir    string `json:"targetConfigDir"`              // Target Claude CLI config dir (empty = default ~/.claude)
	TargetCwd          string `json:"targetCwd"`
	Title              string `json:"title"`
	Model              string `json:"model"`
	SkipIfDuplicate    bool   `json:"skipIfDuplicate,omitempty"`
}

// PushResult reports the created Clean Fork .jsonl and Desktop sidebar index file.
type PushResult struct {
	LocalSessionID   string                     `json:"localSessionId"`
	CLISessionID     string                     `json:"cliSessionId"`
	SidebarIndexPath string                     `json:"sidebarIndexPath"`
	Skipped          bool                       `json:"skipped,omitempty"`
	SkipReason       string                     `json:"skipReason,omitempty"`
	ForkResult       *sanitizer.CleanForkResult `json:"forkResult,omitempty"`
}

// BatchPushItem specifies one session to migrate in a batch run.
type BatchPushItem struct {
	SourceFilePath     string `json:"sourceFilePath"`
	SourceCLISessionID string `json:"sourceCliSessionId,omitempty"`
	TargetCwd          string `json:"targetCwd"`
	Title              string `json:"title"`
	Model              string `json:"model,omitempty"`
}

// BatchPushOptions configures a batch migration into a target Desktop workspace.
type BatchPushOptions struct {
	TargetWorkspaceDir string          `json:"targetWorkspaceDir"`
	TargetConfigDir    string          `json:"targetConfigDir,omitempty"`
	SkipDuplicates     bool            `json:"skipDuplicates"`
	Items              []BatchPushItem `json:"items"`
}

// BatchPushItemResult reports the outcome for a single item in a batch migration.
type BatchPushItemResult struct {
	Title            string `json:"title"`
	SourceSessionID  string `json:"sourceSessionId,omitempty"`
	Status           string `json:"status"` // "migrated", "skipped", "failed"
	Reason           string `json:"reason,omitempty"`
	NewCLISessionID  string `json:"newCliSessionId,omitempty"`
	SidebarIndexPath string `json:"sidebarIndexPath,omitempty"`
	ThinkingDropped  int    `json:"thinkingDropped,omitempty"`
}

// BatchPushResult aggregates the entire batch migration outcome.
type BatchPushResult struct {
	TotalRequested    int                   `json:"totalRequested"`
	MigratedCount     int                   `json:"migratedCount"`
	SkippedCount      int                   `json:"skippedCount"`
	FailedCount       int                   `json:"failedCount"`
	TotalThinkingDrop int                   `json:"totalThinkingDropped"`
	DesktopRunning    bool                  `json:"desktopRunning"`
	Details           []BatchPushItemResult `json:"details"`
}

// SessionsRootDir returns Claude Desktop's claude-code-sessions directory for the current OS.
func SessionsRootDir() string {
	home, _ := os.UserHomeDir()
	switch runtime.GOOS {
	case "darwin":
		if home == "" {
			return ""
		}
		return filepath.Join(home, "Library", "Application Support", "Claude", "claude-code-sessions")
	case "windows":
		appData := os.Getenv("APPDATA")
		if appData == "" && home != "" {
			appData = filepath.Join(home, "AppData", "Roaming")
		}
		if appData == "" {
			return ""
		}
		return filepath.Join(appData, "Claude", "claude-code-sessions")
	default:
		if home == "" {
			return ""
		}
		return filepath.Join(home, ".config", "Claude", "claude-code-sessions")
	}
}

// DetectWorkspaces scans the default Claude Desktop claude-code-sessions directory.
func DetectWorkspaces() []Workspace {
	return DetectWorkspacesInRoot(SessionsRootDir())
}

// DetectWorkspacesInRoot scans a given claude-code-sessions root directory (exported for testing).
func DetectWorkspacesInRoot(root string) []Workspace {
	if root == "" {
		return nil
	}
	accounts, err := os.ReadDir(root)
	if err != nil {
		return nil
	}

	var out []Workspace
	for _, acc := range accounts {
		if !acc.IsDir() || strings.HasPrefix(acc.Name(), ".") {
			continue
		}
		accDir := filepath.Join(root, acc.Name())
		orgs, err := os.ReadDir(accDir)
		if err != nil {
			continue
		}
		for _, org := range orgs {
			if !org.IsDir() || strings.HasPrefix(org.Name(), ".") {
				continue
			}
			wsDir := filepath.Join(accDir, org.Name())
			ws := inspectWorkspace(acc.Name(), org.Name(), wsDir)
			out = append(out, ws)
		}
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].LastActivity.After(out[j].LastActivity)
	})
	if len(out) > 0 {
		out[0].IsMostRecent = true
	}
	return out
}

func inspectWorkspace(accountUUID, orgUUID, wsDir string) Workspace {
	ws := Workspace{
		ID:          accountUUID + "/" + orgUUID,
		AccountUUID: accountUUID,
		OrgUUID:     orgUUID,
		DirPath:     wsDir,
	}
	entries, err := os.ReadDir(wsDir)
	if err != nil {
		return ws
	}

	var latestMod time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "local_") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		ws.SessionCount++
		info, err := e.Info()
		if err != nil {
			continue
		}
		fullPath := filepath.Join(wsDir, e.Name())
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var meta struct {
			Title          string `json:"title"`
			LastActivityAt int64  `json:"lastActivityAt"`
		}
		_ = json.Unmarshal(data, &meta)
		t := info.ModTime()
		if meta.LastActivityAt > 0 {
			t = time.UnixMilli(meta.LastActivityAt)
		}
		if t.After(latestMod) {
			latestMod = t
			ws.LatestTitle = meta.Title
		}
	}
	if latestMod.IsZero() {
		if st, err := os.Stat(wsDir); err == nil {
			latestMod = st.ModTime()
		}
	}
	ws.LastActivity = latestMod.UTC()
	return ws
}

// ListWorkspaceSessions reads all local_*.json sidebar entries inside a single Desktop workspace.
// jsonlLookup optionally maps a cliSessionId -> actual .jsonl file path on disk (from Store).
func ListWorkspaceSessions(wsDir string, claudeProjectsDirs []string, jsonlLookup map[string]string) ([]SidebarSession, error) {
	entries, err := os.ReadDir(wsDir)
	if err != nil {
		return nil, err
	}

	var out []SidebarSession
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "local_") || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(wsDir, e.Name())
		data, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var meta struct {
			SessionID          string `json:"sessionId"`
			CLISessionID       string `json:"cliSessionId"`
			CSBSourceSessionID string `json:"csbSourceSessionId"`
			Title              string `json:"title"`
			Cwd                string `json:"cwd"`
			OriginCwd          string `json:"originCwd"`
			Model              string `json:"model"`
			CompletedTurns     int    `json:"completedTurns"`
			IsArchived         bool   `json:"isArchived"`
			LastActivityAt     int64  `json:"lastActivityAt"`
			CreatedAt          int64  `json:"createdAt"`
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			continue
		}
		cwd := meta.Cwd
		if cwd == "" {
			cwd = meta.OriginCwd
		}
		ts := time.Time{}
		if meta.LastActivityAt > 0 {
			ts = time.UnixMilli(meta.LastActivityAt).UTC()
		} else if meta.CreatedAt > 0 {
			ts = time.UnixMilli(meta.CreatedAt).UTC()
		} else if info, err := e.Info(); err == nil {
			ts = info.ModTime().UTC()
		}

		title := strings.TrimSpace(meta.Title)
		if title == "" {
			title = "Session " + shortPrefix(meta.CLISessionID)
		}

		jsonlPath := resolveJSONLPath(meta.CLISessionID, cwd, claudeProjectsDirs, jsonlLookup)
		out = append(out, SidebarSession{
			LocalSessionID:     meta.SessionID,
			CLISessionID:       meta.CLISessionID,
			CSBSourceSessionID: meta.CSBSourceSessionID,
			IndexPath:          fullPath,
			JSONLPath:          jsonlPath,
			JSONLExists:        jsonlPath != "",
			Title:              title,
			Cwd:                cwd,
			ProjectName:        pathmap.BaseNameCrossOS(cwd),
			Model:              meta.Model,
			CompletedTurns:     meta.CompletedTurns,
			IsArchived:         meta.IsArchived,
			LastActivity:       ts,
		})
	}

	sort.Slice(out, func(i, j int) bool {
		return out[i].LastActivity.After(out[j].LastActivity)
	})
	return out, nil
}

// dedupeIndex holds fast lookup sets built from all existing entries in a target Desktop workspace.
type dedupeIndex struct {
	cliIDs       map[string]bool
	sourceIDs    map[string]bool
	titleCwdKeys map[string]bool
}

func buildDedupeIndex(wsDir string) (*dedupeIndex, error) {
	idx := &dedupeIndex{
		cliIDs:       map[string]bool{},
		sourceIDs:    map[string]bool{},
		titleCwdKeys: map[string]bool{},
	}
	sessions, err := ListWorkspaceSessions(wsDir, nil, nil)
	if err != nil {
		return idx, err
	}
	for _, s := range sessions {
		if s.CLISessionID != "" {
			idx.cliIDs[s.CLISessionID] = true
		}
		if s.CSBSourceSessionID != "" {
			idx.sourceIDs[s.CSBSourceSessionID] = true
		}
		if k := titleCwdKey(s.Title, s.Cwd); k != "" {
			idx.titleCwdKeys[k] = true
		}
	}
	return idx, nil
}

func (d *dedupeIndex) check(cliSessionID, sourceSessionID, title, cwd string) (bool, string) {
	if cliSessionID != "" {
		if d.cliIDs[cliSessionID] {
			return true, "cliSessionId 已存在于目标账号"
		}
		if d.sourceIDs[cliSessionID] {
			return true, "该会话此前已通过 CSB 迁移到目标账号"
		}
	}
	if sourceSessionID != "" {
		if d.cliIDs[sourceSessionID] || d.sourceIDs[sourceSessionID] {
			return true, "源会话已存在于目标账号"
		}
	}
	if k := titleCwdKey(title, cwd); k != "" && d.titleCwdKeys[k] {
		return true, "目标账号已有相同标题与项目的会话"
	}
	return false, ""
}

func (d *dedupeIndex) record(cliSessionID, sourceSessionID, title, cwd string) {
	if cliSessionID != "" {
		d.cliIDs[cliSessionID] = true
	}
	if sourceSessionID != "" {
		d.sourceIDs[sourceSessionID] = true
	}
	if k := titleCwdKey(title, cwd); k != "" {
		d.titleCwdKeys[k] = true
	}
}

func titleCwdKey(title, cwd string) string {
	t := strings.ToLower(strings.TrimSpace(title))
	if t == "" {
		return ""
	}
	c := strings.ToLower(strings.TrimRight(strings.TrimSpace(cwd), `/\`))
	return t + "\x00" + c
}

// DiffWorkspaces compares Source Workspace A against Target Workspace B and marks duplicates automatically.
func DiffWorkspaces(sourceDir, targetDir string, claudeProjectsDirs []string, jsonlLookup map[string]string) (*DiffResult, error) {
	if sourceDir == "" || targetDir == "" {
		return nil, fmt.Errorf("sourceDir and targetDir are required")
	}
	srcSessions, err := ListWorkspaceSessions(sourceDir, claudeProjectsDirs, jsonlLookup)
	if err != nil {
		return nil, fmt.Errorf("read source workspace: %w", err)
	}
	dedupe, err := buildDedupeIndex(targetDir)
	if err != nil {
		return nil, fmt.Errorf("read target workspace: %w", err)
	}

	res := &DiffResult{
		SourceWorkspace: workspaceFromDir(sourceDir),
		TargetWorkspace: workspaceFromDir(targetDir),
		DesktopRunning:  IsClaudeDesktopRunning(),
		Items:           make([]SidebarSession, 0, len(srcSessions)),
	}

	for _, item := range srcSessions {
		if item.IsArchived {
			continue
		}
		res.TotalSource++
		if !item.JSONLExists {
			res.MissingFileCount++
		}
		isDup, reason := dedupe.check(item.CLISessionID, item.CSBSourceSessionID, item.Title, item.Cwd)
		item.AlreadyInTarget = isDup
		item.DuplicateReason = reason
		if isDup {
			res.DuplicateCount++
		} else if item.JSONLExists {
			res.PendingCount++
		}
		res.Items = append(res.Items, item)
	}

	return res, nil
}

func workspaceFromDir(wsDir string) Workspace {
	org := filepath.Base(wsDir)
	acc := filepath.Base(filepath.Dir(wsDir))
	return inspectWorkspace(acc, org, wsDir)
}

// PushToDesktopSidebar creates a sanitized Clean Fork .jsonl and writes a matching
// local_<uuid>.json entry into the target Claude Desktop workspace folder.
func PushToDesktopSidebar(opts PushOptions) (*PushResult, error) {
	if opts.SourceFilePath == "" {
		return nil, fmt.Errorf("sourceFilePath is required")
	}
	if opts.WorkspaceDir == "" {
		return nil, fmt.Errorf("workspaceDir is required")
	}
	if st, err := os.Stat(opts.WorkspaceDir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("target workspace directory does not exist: %s", opts.WorkspaceDir)
	}

	title := strings.TrimSpace(opts.Title)
	if title == "" {
		title = "Migrated Session"
	}
	sourceSID := strings.TrimSpace(opts.SourceCLISessionID)
	if sourceSID == "" {
		sourceSID = strings.TrimSuffix(filepath.Base(opts.SourceFilePath), ".jsonl")
	}

	if opts.SkipIfDuplicate {
		if dedupe, err := buildDedupeIndex(opts.WorkspaceDir); err == nil {
			if isDup, reason := dedupe.check(sourceSID, sourceSID, title, opts.TargetCwd); isDup {
				return &PushResult{
					Skipped:    true,
					SkipReason: reason,
				}, nil
			}
		}
	}

	return pushWithDedupe(opts, title, sourceSID)
}

// BatchPushToDesktopSidebar migrates multiple sessions into a target Desktop account workspace
// with automatic deduplication and per-item reporting.
func BatchPushToDesktopSidebar(opts BatchPushOptions) (*BatchPushResult, error) {
	if opts.TargetWorkspaceDir == "" {
		return nil, fmt.Errorf("targetWorkspaceDir is required")
	}
	if st, err := os.Stat(opts.TargetWorkspaceDir); err != nil || !st.IsDir() {
		return nil, fmt.Errorf("target workspace directory does not exist: %s", opts.TargetWorkspaceDir)
	}

	dedupe, err := buildDedupeIndex(opts.TargetWorkspaceDir)
	if err != nil {
		return nil, fmt.Errorf("inspect target workspace: %w", err)
	}

	out := &BatchPushResult{
		TotalRequested: len(opts.Items),
		DesktopRunning: IsClaudeDesktopRunning(),
		Details:        make([]BatchPushItemResult, 0, len(opts.Items)),
	}

	for _, item := range opts.Items {
		title := strings.TrimSpace(item.Title)
		if title == "" {
			title = "Migrated Session"
		}
		sourceSID := strings.TrimSpace(item.SourceCLISessionID)
		if sourceSID == "" && item.SourceFilePath != "" {
			sourceSID = strings.TrimSuffix(filepath.Base(item.SourceFilePath), ".jsonl")
		}

		if item.SourceFilePath == "" {
			out.FailedCount++
			out.Details = append(out.Details, BatchPushItemResult{
				Title:           title,
				SourceSessionID: sourceSID,
				Status:          "failed",
				Reason:          "本地 .jsonl 对话文件不存在",
			})
			continue
		}

		if opts.SkipDuplicates {
			if isDup, reason := dedupe.check(sourceSID, sourceSID, title, item.TargetCwd); isDup {
				out.SkippedCount++
				out.Details = append(out.Details, BatchPushItemResult{
					Title:           title,
					SourceSessionID: sourceSID,
					Status:          "skipped",
					Reason:          reason,
				})
				continue
			}
		}

		res, err := pushWithDedupe(PushOptions{
			SourceFilePath:     item.SourceFilePath,
			SourceCLISessionID: sourceSID,
			WorkspaceDir:       opts.TargetWorkspaceDir,
			TargetConfigDir:    opts.TargetConfigDir,
			TargetCwd:          item.TargetCwd,
			Title:              title,
			Model:              item.Model,
		}, title, sourceSID)
		if err != nil {
			out.FailedCount++
			out.Details = append(out.Details, BatchPushItemResult{
				Title:           title,
				SourceSessionID: sourceSID,
				Status:          "failed",
				Reason:          err.Error(),
			})
			continue
		}

		dedupe.record(res.CLISessionID, sourceSID, title, res.ForkResult.TargetCwd)
		out.MigratedCount++
		out.TotalThinkingDrop += res.ForkResult.ThinkingBlocksDrop
		out.Details = append(out.Details, BatchPushItemResult{
			Title:            title,
			SourceSessionID:  sourceSID,
			Status:           "migrated",
			NewCLISessionID:  res.CLISessionID,
			SidebarIndexPath: res.SidebarIndexPath,
			ThinkingDropped:  res.ForkResult.ThinkingBlocksDrop,
		})
	}

	return out, nil
}

func pushWithDedupe(opts PushOptions, title, sourceSID string) (*PushResult, error) {
	// 1. Create a sanitized Clean Fork .jsonl (strips thinking signatures & account metadata)
	forkRes, err := sanitizer.CleanForkSession(sanitizer.CleanForkOptions{
		SourceFilePath:  opts.SourceFilePath,
		TargetConfigDir: opts.TargetConfigDir,
		TargetCwd:       opts.TargetCwd,
		NewTitle:        title,
	})
	if err != nil {
		return nil, err
	}

	// 2. Write Claude Desktop local_<uuid>.json index entry matching real Desktop schema
	localID := "local_" + sanitizer.NewUUIDv4()
	nowMs := time.Now().UnixMilli()
	createdMs := forkRes.FirstTimestampMs
	if createdMs <= 0 {
		createdMs = nowMs
	}
	lastActivityMs := nowMs
	lastUserMs := forkRes.LastUserTimestampMs
	if lastUserMs <= 0 {
		lastUserMs = lastActivityMs
	}

	model := strings.TrimSpace(opts.Model)
	if model == "" {
		model = "claude-sonnet-4-5"
	}

	realCwd := forkRes.TargetCwd
	if resolved, err := filepath.EvalSymlinks(forkRes.TargetCwd); err == nil && resolved != "" {
		realCwd = resolved
	}

	completedTurns := forkRes.CompletedTurns
	if completedTurns <= 0 {
		completedTurns = 1
	}

	sidebarDoc := map[string]any{
		"sessionId":                 localID,
		"cliSessionId":              forkRes.NewSessionID,
		"lastAssistantCliSessionId": forkRes.NewSessionID,
		"csbSourceSessionId":        sourceSID,
		"cwd":                       forkRes.TargetCwd,
		"originCwd":                 forkRes.TargetCwd,
		"folderPlace": map[string]any{
			"cwd":      forkRes.TargetCwd,
			"realPath": realCwd,
		},
		"title":                     title,
		"titleSource":               "user",
		"titleSetAtMs":              float64(nowMs),
		"model":                     model,
		"completedTurns":            completedTurns,
		"createdAt":                 createdMs,
		"indexedAt":                 createdMs,
		"lastActivityAt":            lastActivityMs,
		"lastFocusedAt":             lastActivityMs,
		"lastTurnEdgeAt":            lastActivityMs,
		"latestUserFrameAt":         lastUserMs,
		"isArchived":                false,
		"autoChosenInApp":           true,
		"permissionMode":            "default",
		"chromePermissionMode":      "default",
		"turnBoxDeclared":           true,
		"turnBoxMounted":            true,
		"interruptedAwaitingPerson": nil,
		"startedFromEnvironmentId":  nil,
		"alwaysAllowedReasons":      []string{},
		"sessionPermissionUpdates":  []any{},
		"spawnSeed":                 map[string]any{},
	}
	if forkRes.LastAssistantUUID != "" {
		sidebarDoc["lastAssistantUuid"] = forkRes.LastAssistantUUID
	} else if forkRes.LastWrittenUUID != "" {
		sidebarDoc["lastAssistantUuid"] = forkRes.LastWrittenUUID
	}

	data, err := json.MarshalIndent(sidebarDoc, "", "  ")
	if err != nil {
		return nil, err
	}

	indexPath := filepath.Join(opts.WorkspaceDir, localID+".json")
	if err := os.WriteFile(indexPath, append(data, '\n'), 0o600); err != nil {
		return nil, fmt.Errorf("write desktop sidebar index: %w", err)
	}

	return &PushResult{
		LocalSessionID:   localID,
		CLISessionID:     forkRes.NewSessionID,
		SidebarIndexPath: indexPath,
		ForkResult:       forkRes,
	}, nil
}

func resolveJSONLPath(cliSessionID, cwd string, projectsDirs []string, lookup map[string]string) string {
	if cliSessionID == "" {
		return ""
	}
	if lookup != nil {
		if fp, ok := lookup[cliSessionID]; ok && fp != "" {
			if st, err := os.Stat(fp); err == nil && !st.IsDir() {
				return fp
			}
		}
	}
	enc := ""
	if cwd != "" {
		enc = pathmap.EncodeProjectPath(cwd)
	}
	for _, pdir := range projectsDirs {
		if pdir == "" {
			continue
		}
		if enc != "" {
			cand := filepath.Join(pdir, enc, cliSessionID+".jsonl")
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
		}
		// Fallback scan across project subdirs inside pdir
		if subs, err := os.ReadDir(pdir); err == nil {
			for _, sub := range subs {
				if !sub.IsDir() {
					continue
				}
				cand := filepath.Join(pdir, sub.Name(), cliSessionID+".jsonl")
				if st, err := os.Stat(cand); err == nil && !st.IsDir() {
					return cand
				}
			}
		}
	}
	return ""
}

// IsClaudeDesktopRunning checks (best-effort) whether the Claude Desktop GUI app is running
// so the UI can remind the user to restart it after pushing to the sidebar.
func IsClaudeDesktopRunning() bool {
	switch runtime.GOOS {
	case "darwin":
		err := exec.Command("pgrep", "-x", "Claude").Run()
		return err == nil
	case "windows":
		out, err := exec.Command("tasklist", "/FI", "IMAGENAME eq Claude.exe").Output()
		return err == nil && strings.Contains(strings.ToLower(string(out)), "claude.exe")
	default:
		return false
	}
}

func shortPrefix(s string) string {
	if len(s) <= 8 {
		return s
	}
	return s[:8]
}
