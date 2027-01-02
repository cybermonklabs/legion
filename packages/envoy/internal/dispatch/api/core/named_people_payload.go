package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func (f *namedPeopleFilter) approvalRecipient(project string, raw json.RawMessage) (json.RawMessage, error) {
	const member = "waiting_on_person"
	start, end, found := TopLevelMember(raw, member)
	if !found {
		return raw, nil
	}
	var recipient string
	if err := json.Unmarshal(raw[start:end], &recipient); err != nil {
		return nil, err
	}
	names, err := f.names(project)
	if err != nil {
		return nil, err
	}
	if _, named := slices.BinarySearch(names, recipient); named {
		return raw, nil
	}
	members, err := BodyMembers(raw)
	if err != nil {
		return nil, err
	}
	return WithoutMembers(raw, members, []string{member}), nil
}

func (s *Server) filterEventNamedPeople(ctx context.Context, events []model.Event) error {
	viewer, limited := RestrictedPersonViewer(ctx)
	if !limited {
		return nil
	}
	filter := namedPeopleFilter{ctx: ctx, q: s.Deps.Store.Pool, viewer: viewer}
	for i := range events {
		event := &events[i]
		raw, ok := event.Payload.(json.RawMessage)
		if !ok {
			continue
		}
		if event.Type == model.AskOpened.Type() && bytes.Contains(raw, []byte(`"waiting_on_person"`)) {
			var err error
			raw, err = filter.approvalRecipient(event.Project, raw)
			if err != nil {
				return fmt.Errorf("filter approval recipient of event %d: %w", event.ID, err)
			}
			event.Payload = raw
		}
		if !bytes.Contains(raw, []byte(`"thread_logins"`)) {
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
