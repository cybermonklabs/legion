package calls

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/visible"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// ServesDaemon reports whether the read service answers the Legion daemon of project about session. It goes by the
// session's last entry in the log: that one has to stand on the new path, and the projects of its rights must not hide
// the session from the daemon (visible.HidesSession). It writes nothing and reads no store of the mail.
func (c *Calls) ServesDaemon(ctx context.Context, conns stores.Conns, project, session string) (bool, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Daemon, new(bus.LeaderAsks))
	if err != nil {
		return false, err
	}
	last, err := readAnew(func() (stores.MessageReading, error) { return store.ReadList(ctx, session) })
	if err != nil {
		return false, err
	}
	stands, entry, err := forms.Landed(last.Value, bus.Stream)
	switch {
	case err != nil:
		return false, &lists.TryAgain{Why: "the session's last entry is not readable", Err: err}
	case stands == nil || entry.Kind() == listentry.MoveEnd:
		return false, nil
	}
	var rights native.CanonicalScope
	if err := json.Unmarshal(entry.List.Scope, &rights); err != nil {
		return false, &lists.TryAgain{Why: "the rights of the session's last entry are not readable", Err: err}
	}
	hidden, readable := visible.HidesSession([]string{project}, rights.Projects, true, func() visible.PrivateList {
		return c.settings.Private.List(ctx, conns)
	})
	if !readable {
		return false, &lists.TryAgain{Why: "the list of private projects is not readable"}
	}
	return !hidden, nil
}
