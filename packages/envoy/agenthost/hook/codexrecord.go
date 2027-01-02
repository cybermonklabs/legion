package hook

type codexSessionRecord struct {
	SessionID       string
	TranscriptPath  string
	CodexHome       string
	Cwd             string
	Source          *string
	Generation      *string
	CodexExecutable *string
	CodexStarted    *string
	zodOrder        bool
}

func (r *Run) sharedCodexGeneration(pd string, codex processIdentity, thread string) (string, bool, error) {
	return "", false, nil
}

func recordOfProcess(record *codexSessionRecord, started string) bool {
	return record.CodexStarted != nil && *record.CodexStarted == started
}
