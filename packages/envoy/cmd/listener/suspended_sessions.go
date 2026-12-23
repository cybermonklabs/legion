package main

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	nats "github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

var markProjectKey = regexp.MustCompile(contracts.ProjectKeyPattern)

type suspendedRegistration struct {
	info  listenerwire.SessionInfo
	scope sessionScope
}

type sessionMarkReader func(context.Context, []string) ([]suspendedRegistration, error)

type sessionListingOptions struct {
	marks             sessionMarkReader
	dispatchPrincipal string
}

type sessionMarkStore struct {
	keys    func(context.Context, string, string) ([]string, error)
	request bus.SessionMarkRequest
}

func (s sessionMarkStore) list(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
	if ids == nil {
		keys, err := s.keys(ctx, native.SessionMarksBucket, native.SessionMarkKeyPrefix+">")
		if errors.Is(err, nats.ErrStreamNotFound) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ids = keys[:0]
		for _, key := range keys {
			if id, ok := strings.CutPrefix(key, native.SessionMarkKeyPrefix); ok {
				ids = append(ids, id)
			}
		}
	}
	group, readCtx := errgroup.WithContext(ctx)
	group.SetLimit(16)
	rows := make([]suspendedRegistration, len(ids))
	for i, id := range ids {
		if !native.ValidNativeSessionID(id) {
			continue
		}
		if readCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			data, err := bus.ReadSessionMark(readCtx, s.request, id)
			if err != nil {
				return err
			}
			if len(data) != 0 {
				rows[i] = decodeSuspendedRegistration(id, data)
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(row suspendedRegistration) bool { return !row.scope.known }), nil
}

// The registration list arrives sorted by session ID. A replacement keeps its position.
// Only a registration with the same verified scope can supply fields outside the mark.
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
			rows[i].State, rows[i].MarkedAt, rows[i].Projects = info.State, info.MarkedAt, info.Projects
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

func decodeSuspendedRegistration(id string, data []byte) suspendedRegistration {
	mark, err := native.DecodeSessionMark(data)
	if err != nil || !mark.Standing || mark.MarkedAt == "" || !utf8.Valid(data) ||
		len(mark.Title) > 256 || len(mark.Host) > 64 {
		return suspendedRegistration{}
	}
	var visibility struct {
		Projects []string        `json:"projects"`
		Unknown  json.RawMessage `json:"unknown"`
	}
	if json.Unmarshal(mark.Visibility, &visibility) != nil || visibility.Projects == nil ||
		visibility.Unknown != nil || len(visibility.Projects) > 64 {
		return suspendedRegistration{}
	}
	for i, key := range visibility.Projects {
		if !markProjectKey.MatchString(key) || (i != 0 && visibility.Projects[i-1] >= key) {
			return suspendedRegistration{}
		}
	}
	return suspendedRegistration{
		info: listenerwire.SessionInfo{
			SessionID: id, State: listenerwire.SessionSuspended, MarkedAt: mark.MarkedAt,
			Title: mark.Title, Host: mark.Host,
			Roles: []string{}, Topics: []string{}, Capabilities: []string{},
		},
		scope: sessionScope{projects: visibility.Projects, known: true},
	}
}
