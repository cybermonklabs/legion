package main

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const namesOfNewSession = 3

type sessionNames struct {
	holder     map[supervise.Hold]string
	recordedBy map[supervise.Hold][]string
	heldBy     map[string]int
}

func readSessionNames(ctx context.Context, conn *pgx.Conn) (*sessionNames, error) {
	names := &sessionNames{holder: map[supervise.Hold]string{}, recordedBy: map[supervise.Hold][]string{}, heldBy: map[string]int{}}
	rows, err := conn.Query(ctx, "select kind, name, claim from claim_sessions")
	if err != nil {
		return nil, err
	}
	var kind, name, agent, session, file string
	if _, err := pgx.ForEachRow(rows, []any{&kind, &name, &agent}, func() error {
		names.holder[supervise.Hold{Kind: supervise.HoldKind(kind), Name: name}] = agent
		names.heldBy[agent]++
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = conn.Query(ctx, `select token, coalesce(session, ''), coalesce(session_file, '') from claims
		union all select token, coalesce(abandoned_session->>'session', ''), coalesce(abandoned_session->>'sessionFile', '')
			from claims where coalesce(abandoned_session->>'released', '') = ''`)
	if err != nil {
		return nil, err
	}
	_, err = pgx.ForEachRow(rows, []any{&agent, &session, &file}, func() error {
		for _, name := range supervise.RecordedHolds(session, file) {
			names.recordedBy[name] = append(names.recordedBy[name], agent)
		}
		return nil
	})
	return names, err
}

func (n *sessionNames) belongTo(held supervise.Claim) bool {
	names, agent := supervise.RecordedHolds(held.Session, held.SessionFile), string(held.Token)
	if held.Session != "" && held.SessionFile == "" {
		names = append(names, supervise.Hold{Kind: supervise.HoldFileID, Name: held.Session})
	}
	if n.heldBy[agent]+namesOfNewSession > supervise.MaxHeldNamesPerClaim || len(supervise.UnholdableNames(held.Session, held.SessionFile)) != 0 {
		return false
	}
	return !slices.ContainsFunc(names, func(name supervise.Hold) bool {
		if holder, given := n.holder[name]; given {
			return holder != agent
		}
		return slices.ContainsFunc(n.recordedBy[name], func(by string) bool { return by != agent })
	})
}
