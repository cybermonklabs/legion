package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

type suspendedRegistration struct {
	info  listenerwire.SessionInfo
	scope sessionScope
}

type sessionMarkReader func(context.Context, []string) (rows []suspendedRegistration, partial bool, err error)

type sessionListingOptions struct {
	marks             sessionMarkReader
	dispatchPrincipal string
}

type sessionMarkStore struct {
	store    *markstore.Store
	projects func(context.Context, string, string) (*native.Projects, error)
	owners   marks.Owners
}

func (d *listenerDeps) listSuspendedSessions(ctx context.Context, ids []string) ([]suspendedRegistration, bool, error) {
	// The bus may replace a closed connection, so a listing takes the current one.
	// The bus already disables its reconnect buffer, as markstore requires.
	conn := d.client.Connection()
	store, err := markstore.New(conn, "listener", nil)
	if err != nil {
		return nil, true, err
	}
	reader := sessionMarkStore{
		store:  store,
		owners: d.markOwners,
		projects: func(ctx context.Context, owner, session string) (*native.Projects, error) {
			return readMarkProjects(ctx, conn, owner, session)
		},
	}
	return reader.list(ctx, ids)
}

func (s sessionMarkStore) list(ctx context.Context, ids []string) ([]suspendedRegistration, bool, error) {
	partial := false
	var completeStore string
	for _, owner := range slices.Sorted(maps.Keys(s.owners)) {
		reading, err := s.store.Read(ctx, owner, "")
		if err != nil || !reading.IsComplete() {
			partial = true
			continue
		}
		if completeStore != "" && completeStore != reading.Store {
			partial = true
		}
		completeStore = reading.Store
	}
	news, err := s.store.Since(ctx, markstore.Position{})
	if err != nil {
		return nil, true, err
	}
	if completeStore != "" && completeStore != news.Next.Store {
		partial = true
	}

	asked := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		asked[id] = struct{}{}
	}
	var group errgroup.Group
	group.SetLimit(16)
	var visibilityUnknown atomic.Bool
	rows := make([]suspendedRegistration, len(news.Entries))
	for i, entry := range news.Entries {
		if _, wanted := asked[entry.Session]; ids != nil && !wanted {
			continue
		}
		standing, mark := entry.Judge()
		switch standing {
		case marks.Unknown:
			partial = true
		case marks.Stands:
			group.Go(func() error {
				projects, err := s.projects(ctx, entry.Owner, entry.Session)
				if err != nil {
					return err
				}
				viewers, ok := marks.Viewers(mark, projects)
				if !ok {
					visibilityUnknown.Store(true)
					return nil
				}
				at, err := mark.At.UTC().MarshalText()
				if err != nil {
					return err
				}
				rows[i] = suspendedRegistration{
					info: listenerwire.SessionInfo{
						SessionID: entry.Session, Owner: entry.Owner, State: listenerwire.SessionSuspended, MarkedAt: string(at),
						Title: mark.Title, Host: mark.Host,
						Roles: []string{}, Topics: []string{}, Capabilities: []string{},
					},
					scope: sessionScope{projects: viewers, known: true},
				}
				return nil
			})
		}
	}
	err = group.Wait()
	rows = slices.DeleteFunc(rows, func(row suspendedRegistration) bool { return !row.scope.known })
	return rows, partial || visibilityUnknown.Load() || err != nil, err
}

func readMarkProjects(ctx context.Context, conn *nats.Conn, owner, session string) (*native.Projects, error) {
	key, err := native.ProjectsKey(owner, session)
	if err != nil {
		return nil, err
	}
	const prefix = "$JS.API.DIRECT.GET.KV_" + native.FanoutBucket + ".$KV." + native.FanoutBucket + "."
	answer, err := conn.RequestWithContext(ctx, prefix+key, nil)
	if err != nil {
		return nil, fmt.Errorf("read suspension projects: %w", err)
	}
	switch status := answer.Header.Get("Status"); status {
	case "":
	case "404":
		return nil, nil
	default:
		return nil, fmt.Errorf("read suspension projects: %s %s", status, answer.Header.Get("Description"))
	}
	switch answer.Header.Get("KV-Operation") {
	case "DEL", "PURGE":
		return nil, nil
	}
	projects, err := native.DecodeProjects(answer.Data)
	if err != nil {
		return nil, err
	}
	return &projects, nil
}

// An excluded row says nothing about the completeness of the mark store. A visible mark can keep
// registration fields only from a row with the same verified scope. The result stays sorted by ID.
func mergeSuspendedRows(rows []listenerwire.SessionInfo, marked []suspendedRegistration, held map[string][]string, scope *edgeScope, hold *privateHold, titleFilter string, allowMarkOnlyRows bool) ([]listenerwire.SessionInfo, error) {
	registered := len(rows)
	dropped := false
	for _, mark := range marked {
		info := mark.info
		if scope != nil && !slices.ContainsFunc(mark.scope.projects, func(project string) bool {
			return slices.Contains(scope.projects, project)
		}) {
			continue
		}
		hidden, err := hold.hidesScope(mark.scope)
		if err != nil {
			return nil, err
		}
		if hidden {
			continue
		}
		info.Projects = &mark.scope.projects
		i, found := slices.BinarySearchFunc(rows[:registered], info.SessionID, compareSessionID)
		if found && rows[i].Projects != nil && slices.Equal(*rows[i].Projects, mark.scope.projects) {
			rows[i].State, rows[i].MarkedAt, rows[i].Projects, rows[i].Owner = info.State, info.MarkedAt, info.Projects, info.Owner
			continue
		}
		if !allowMarkOnlyRows || !strings.Contains(info.Title, titleFilter) {
			if found {
				// Keep the position valid for the search until all marks have been read.
				rows[i].State = ""
				dropped = true
			}
			continue
		}
		info.Roles, err = hold.roles(scope.roles(held[info.SessionID]))
		if err != nil {
			return nil, err
		}
		if found {
			rows[i] = info
		} else {
			rows = append(rows, info)
		}
	}
	if len(rows) > registered {
		slices.SortFunc(rows, func(a, b listenerwire.SessionInfo) int { return compareSessionID(a, b.SessionID) })
	}
	if dropped {
		rows = slices.DeleteFunc(rows, func(info listenerwire.SessionInfo) bool { return info.State == "" })
	}
	return rows, nil
}

func compareSessionID(info listenerwire.SessionInfo, id string) int {
	return strings.Compare(info.SessionID, id)
}
