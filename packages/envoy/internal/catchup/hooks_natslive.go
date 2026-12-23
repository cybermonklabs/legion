//go:build natslive

package catchup

import "context"

// SetRecordWriting gives cfg's recordWriting point f, called before the function cfg holds there
// already, so a test outside this package holds a replica's conditional record writes
// (catchuptest.HoldRegistrationCommit). SetHooks sets every point anew, so call it after SetHooks.
func SetRecordWriting(cfg *Config, f func(ctx context.Context, subject string)) {
	held := cfg.hooks.recordWriting
	cfg.hooks.recordWriting = func(ctx context.Context, subject string) {
		f(ctx, subject)
		if held != nil {
			held(ctx, subject)
		}
	}
}
