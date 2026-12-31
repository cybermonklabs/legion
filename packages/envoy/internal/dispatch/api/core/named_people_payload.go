package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const LimitedEventAudience = " An event names the recipient of a post, the agent of a subscription and the holder of a claim only to a caller who may see that agent. A limited member's thread_logins names only people visible on items in the event's project. The limited member's answer is not cached."

type namedPeopleFilter struct {
	ctx     context.Context
	q       Queryer
	viewer  model.Viewer
	byScope map[string][]string
}

func (f *namedPeopleFilter) names(project string) ([]string, error) {
	if names, ok := f.byScope[project]; ok {
		return names, nil
	}
	stop := AuthTimeOf(f.ctx).Span()
	names, err := ProjectNamedPeople(f.ctx, f.q, f.viewer, project, nil)
	stop()
	if err != nil {
		return nil, err
	}
	if f.byScope == nil {
		f.byScope = make(map[string][]string)
	}
	slices.Sort(names)
	f.byScope[project] = names
	return names, nil
}

func (s *Server) filterEventThreadLogins(ctx context.Context, events []model.Event) error {
	viewer, limited := RestrictedPersonViewer(ctx)
	if !limited {
		return nil
	}
	filter := namedPeopleFilter{ctx: ctx, q: s.Deps.Store.Pool, viewer: viewer}
	for i := range events {
		event := &events[i]
		raw, ok := event.Payload.(json.RawMessage)
		if !ok || !bytes.Contains(raw, []byte(`"thread_logins"`)) {
			continue
		}
		start, end, found := TopLevelMember(raw, "thread_logins")
		if !found {
			continue
		}
		var logins []string
		if err := json.Unmarshal(raw[start:end], &logins); err != nil {
			return fmt.Errorf("decode event %d thread logins: %w", event.ID, err)
		}
		if len(logins) == 0 {
			continue
		}
		names, err := filter.names(event.Project)
		if err != nil {
			return err
		}
		kept := slices.DeleteFunc(logins, func(login string) bool {
			_, seen := slices.BinarySearch(names, login)
			return !seen
		})
		if len(kept) != len(logins) {
			encoded, err := json.Marshal(kept)
			if err != nil {
				return fmt.Errorf("encode event %d thread logins: %w", event.ID, err)
			}
			event.Payload = json.RawMessage(slices.Concat(raw[:start], encoded, raw[end:]))
		}
	}
	return nil
}
