package hook

import "context"

type servedCodexSession struct {
	Record     *codexSessionRecord
	IsMoveOver bool
}

func (r *Run) readServedCodexSession(pd string, pid int) (*servedCodexSession, error) {
	return nil, nil
}

func (r *Run) serveCodexSession(ctx context.Context, pd string, pid int, record *codexSessionRecord) error {
	return nil
}
