package hooks

import (
	"context"
	"path/filepath"

	"github.com/sjawhar/envoy/agenthost/hooks/dispatchsettings"
	"github.com/sjawhar/envoy/agenthost/hooks/kit"
)

func init() {
	register(Duty{
		Name:  "stop-open-asks",
		Short: "Remind the session of its old open Dispatch asks at a turn's end (Stop)",
		Hosts: []Host{Claude, Codex},
		Run:   runStopOpenAsks,
	})
}

var stopInputSchema = []zodField{
	{Key: "session_id", Min: 1},
	{Key: "cwd", Optional: true, Catch: true},
	{Key: "stop_hook_active", Unknown: true},
}

func runStopOpenAsks(ctx context.Context, run *Invocation) int {
	if err := stopOpenAsks(ctx, run); err != nil {
		run.Warnf("the turn-end stale-ask check sent no reminder — %s", kit.MessageFor(err))
	}
	return 0
}

func stopOpenAsks(ctx context.Context, run *Invocation) error {
	value, err := run.ParseInput()
	if err != nil {
		return err
	}
	input, err := parseZodObject(value, stopInputSchema)
	if err != nil {
		return err
	}
	if active, _ := input.Get("stop_hook_active"); active == true {
		return nil
	}
	thresholdSeconds := run.staleAskThresholdSeconds()
	if thresholdSeconds == 0 {
		return nil
	}
	session, _ := optionalString(input, "session_id")
	if pod, ok := run.podSession(); ok {
		session = pod
	}
	stateDirectory, err := run.SessionDirectory(session)
	if err != nil {
		return err
	}
	if fileExists(filepath.Join(stateDirectory, "update-answered")) {
		return nil
	}
	var cwd *string
	if text, ok := optionalString(input, "cwd"); ok {
		cwd = &text
	}
	directory := run.projectDirectory(run.cwdOr(cwd))
	result := dispatchsettings.Resolve(ctx, dispatchsettings.SessionConfigFile(string(run.Host), run.SettingsEnv()), run.SettingsEnv(), dispatchsettings.Options{
		Cwd:     directory,
		Session: session,
		Held:    &run.Held,
		Stderr:  run.Held.Writer(run.Stderr),
	})
	dispatch := result.Dispatch
	if !dispatch.Enabled {
		if dispatch.Error != nil {
			run.Warnf("the turn-end stale-ask check has no Dispatch — %s", *dispatch.Error)
		}
		return nil
	}
	read := openAsksRead(ctx, run, dispatch, session, directory)
	if read.Reason != "" {
		run.Warnf("the turn-end stale-ask check sent no reminder — %s", read.Reason)
		return nil
	}
	ledger := readStaleAskLedger(stateDirectory)
	base := dispatch.URL
	if dispatch.PublicURL != nil {
		base = *dispatch.PublicURL
	}
	evaluated, err := evaluateStaleAsks(read.Snapshot, ledger, staleAskOptions{
		thresholdSeconds: thresholdSeconds,
		linkBase:         LinkBaseOf(base),
		nowMs:            float64(run.Now().UnixMilli()),
		host:             run.Host,
	})
	if err != nil {
		return err
	}
	if !sameStaleAskLedger(ledger, evaluated.nextLedger) {
		if err := writeStaleAskLedger(stateDirectory, evaluated.nextLedger); err != nil {
			return err
		}
	}
	if evaluated.prompt != nil {
		run.Out(kit.StringifyValue(kit.Object{{Key: "decision", Value: "block"}, {Key: "reason", Value: *evaluated.prompt}}))
	}
	return nil
}
