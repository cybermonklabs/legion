package api

import "context"

// ChangeWriter writes the words of a plan that the person did not give, and says how many tokens
// that took. The agent process calls it; the server holds it as the mark that a model is
// configured.
type ChangeWriter interface {
	Write(ctx context.Context, system, input string) (string, int, error)
}

func (s *server) plansChanges() bool {
	return s.deps.Decider != nil && s.deps.ChangeWriter != nil
}
