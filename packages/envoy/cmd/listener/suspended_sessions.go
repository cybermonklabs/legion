package main

import (
	"context"
	"errors"
	"slices"
	"strings"

	nats "github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

type suspendedRegistration struct {
	info  listenerwire.SessionInfo
	scope sessionScope
	// withheld is a mark that may stand but that no list shows: unreadable, without a verified
	// visibility, or one whose absence or end the stream's leader did not confirm.
	withheld bool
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

// list reads each mark the stream leader's index of the bucket lists, or of those the ones ids
// names. A direct get can come from a replica that has not stored a listed key's newest value, so
// an answer that a mark is absent or ended counts only once the leader gives it too; a mark the
// leader does not answer for is withheld, which keeps the list from saying it is complete.
func (s sessionMarkStore) list(ctx context.Context, ids []string) ([]suspendedRegistration, error) {
	keys, err := s.keys(ctx, native.MarksBucket, native.MarkRecordKeyPrefix+">")
	if errors.Is(err, nats.ErrStreamNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var asked map[string]bool
	if ids != nil {
		asked = make(map[string]bool, len(ids))
		for _, id := range ids {
			asked[id] = true
		}
	}
	listed := make([]string, 0, len(keys))
	for _, key := range keys {
		if id, ok := strings.CutPrefix(key, native.MarkRecordKeyPrefix); ok && native.ValidNativeSessionID(id) && (asked == nil || asked[id]) {
			listed = append(listed, id)
		}
	}
	group, readCtx := errgroup.WithContext(ctx)
	group.SetLimit(16)
	rows := make([]suspendedRegistration, len(listed))
	for i, id := range listed {
		if readCtx.Err() != nil {
			break
		}
		group.Go(func() (err error) {
			rows[i], err = s.read(readCtx, id)
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(rows, func(row suspendedRegistration) bool { return !row.scope.known && !row.withheld }), nil
}

// read takes a standing or unreadable mark from the direct get, and asks the stream leader where
// the direct get finds the mark absent or ended. A zero row is a mark that does not stand.
func (s sessionMarkStore) read(ctx context.Context, id string) (suspendedRegistration, error) {
	data, err := bus.ReadSessionMark(ctx, s.request, id)
	if err != nil {
		return suspendedRegistration{}, err
	}
	if row, stands := decodeSuspendedRegistration(id, data); stands {
		return row, nil
	}
	data, err = bus.ReadSessionMarkAtLeader(ctx, s.request, id)
	if err != nil {
		return withheldRegistration(id), nil
	}
	row, _ := decodeSuspendedRegistration(id, data)
	return row, nil
}

// The registration list arrives sorted by session ID. A replacement keeps its position.
// Only a registration with the same verified scope can supply fields outside the mark.
// complete reports that the list leaves out no mark that may stand.
func mergeSuspendedRows(rows []listenerwire.SessionInfo, marked []suspendedRegistration, held map[string][]string, scope *edgeScope, hold *privateHold, titleFilter string, allowMarkOnlyRows bool) (merged []listenerwire.SessionInfo, complete bool, err error) {
	registered := len(rows)
	dropped := false
	complete = true
	for _, mark := range marked {
		if mark.withheld {
			complete = false
			continue
		}
		info := mark.info
		if scope != nil && !slices.ContainsFunc(mark.scope.projects, func(project string) bool {
			return slices.Contains(scope.projects, project)
		}) {
			complete = false
			continue
		}
		hidden, err := hold.hidesScope(mark.scope)
		if err != nil {
			return nil, false, err
		}
		if hidden {
			complete = false
			continue
		}
		info.Projects = &mark.scope.projects
		i, found := slices.BinarySearchFunc(rows[:registered], info.SessionID, compareSessionID)
		if found && rows[i].Projects != nil && slices.Equal(*rows[i].Projects, mark.scope.projects) {
			rows[i].State, rows[i].MarkedAt, rows[i].Projects = info.State, info.MarkedAt, info.Projects
			continue
		}
		if !allowMarkOnlyRows || !strings.Contains(info.Title, titleFilter) {
			complete = false
			if found {
				// Keep the position valid for the search until all marks have been read.
				rows[i].State = ""
				dropped = true
			}
			continue
		}
		info.Roles, err = hold.roles(scope.roles(held[info.SessionID]))
		if err != nil {
			return nil, false, err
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
	return rows, complete, nil
}

func compareSessionID(info listenerwire.SessionInfo, id string) int {
	return strings.Compare(info.SessionID, id)
}

func withheldRegistration(id string) suspendedRegistration {
	return suspendedRegistration{info: listenerwire.SessionInfo{SessionID: id}, withheld: true}
}

// decodeSuspendedRegistration reads one stored value of mark.<sid> with the native mark contract.
// stands is false for no value and for an ended mark, which show no row; a record the contract
// refuses may stand, so it is withheld. The bounds of the title, the host and the visibility's
// project keys are the contract's.
func decodeSuspendedRegistration(id string, data []byte) (row suspendedRegistration, stands bool) {
	if data == nil {
		return suspendedRegistration{}, false
	}
	record, err := bus.DecodeSessionMark(id, data)
	if err != nil {
		return withheldRegistration(id), true
	}
	if record.Ended != nil {
		return suspendedRegistration{}, false
	}
	visibility := record.Visibility()
	if !visibility.Known {
		return withheldRegistration(id), true
	}
	return suspendedRegistration{
		info: listenerwire.SessionInfo{
			SessionID: id, State: listenerwire.SessionSuspended, MarkedAt: record.MarkedAtText(),
			Title: markText(record.Title), Host: markText(record.Host),
			Roles: []string{}, Topics: []string{}, Capabilities: []string{},
		},
		scope: sessionScope{projects: visibility.Projects, known: true},
	}, true
}

func markText(text *string) string {
	if text == nil {
		return ""
	}
	return *text
}
