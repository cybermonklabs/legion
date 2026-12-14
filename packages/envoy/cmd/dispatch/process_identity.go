package main

import (
	"context"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// processIdentity is who this process is to the database: the instance it registers and runs its
// document service under, and the capability keys its build declares. The command makes it once,
// before the server and the subcommands fork and before anything connects (prepareStartup), and
// hands it on explicitly: every connection the process opens carries it (storeOptions).
type processIdentity struct {
	Instance     string
	Capabilities []string
}

// builtInCapabilities are the capability keys this build implements, sorted. A consumer build
// appends its own keys here in code and keeps the ones it inherits.
var builtInCapabilities = []string{"restore-events"}

// newProcessIdentity is a new instance with the build's capabilities.
func newProcessIdentity() processIdentity {
	return processIdentity{Instance: uuid.NewString(), Capabilities: slices.Clone(builtInCapabilities)}
}

// storeOptions are the options every open of the database passes, so each session the open makes
// carries the identity as startup settings, which a reset keeps (store.WithRuntimeParams).
func (p processIdentity) storeOptions() []store.OpenOption {
	return []store.OpenOption{store.WithRuntimeParams(map[string]string{
		"dispatch.instance":     p.Instance,
		"dispatch.capabilities": strings.Join(p.Capabilities, ","),
	})}
}

// logPoolSessionIdentity logs the instance and capabilities one session of pool carries, as the
// database reads them, under the pool's name: another session's custom settings are not visible
// through pg_stat_activity, so the process reports its own. A read that fails is logged at WARN.
func logPoolSessionIdentity(ctx context.Context, name string, pool store.Queryer) {
	var instance, capabilities string
	if err := pool.QueryRow(ctx, `select current_setting('dispatch.instance'), current_setting('dispatch.capabilities')`).Scan(&instance, &capabilities); err != nil {
		slog.Warn("dispatch: read a pool's session identity", "pool", name, "error", err)
		return
	}
	slog.Info("dispatch: pool session identity", "pool", name, "instance", instance, "capabilities", capabilities)
}
