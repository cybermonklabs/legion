package api

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	issueMarkEvent   = "user_state.updated"
	pinnedItemPrefix = "pinned_items:"
)

const findablePinsStatement = `
	select 'event:' || e.id from events e where e.id = any($1::bigint[]) and ` + eventPeopleKnown + `
	union all select 'ask:' || id from asks where id = any($2::uuid[])
	union all select 'comment:' || id from comments where id = any($3::uuid[])
	union all select 'message:' || id from messages where id = any($4::uuid[])
	union all select 'handoff:' || id from handoffs where id = any($5::uuid[])`

type issueMarkPins struct {
	Login string `json:"login"`
	State struct {
		Dismissed []string `json:"dismissed"`
	} `json:"state"`
}

func pinsOfMark(event model.Event) (issueMarkPins, error) {
	var mark issueMarkPins
	raw, ok := event.Payload.(json.RawMessage)
	if event.Type != issueMarkEvent || !ok {
		return mark, nil
	}
	return mark, json.Unmarshal(raw, &mark)
}

func pinnerOf(who model.Actor, viewer model.Viewer) string {
	if !who.Credential.Holds(model.ScopePerson) {
		return ""
	}
	return model.CanonicalLogin(viewer.Person)
}

func (s *server) findablePins(ctx context.Context, pins []string) (map[string]bool, error) {
	var events []int64
	items := map[string][]uuid.UUID{}
	for _, pin := range pins {
		kind, id, _ := strings.Cut(strings.TrimPrefix(pin, pinnedItemPrefix), ":")
		if kind == "event" {
			if event, err := strconv.ParseInt(id, 10, 64); err == nil {
				events = append(events, event)
			}
		} else if item, err := uuid.Parse(id); err == nil {
			items[kind] = append(items[kind], item)
		}
	}
	rows, err := s.deps.Store.Pool.Query(ctx, findablePinsStatement, events, items["ask"], items["comment"], items["message"], items["handoff"])
	if err != nil {
		return nil, fmt.Errorf("read the pinned items: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the pinned items: %w", err)
	}
	findable := make(map[string]bool, len(found))
	for _, item := range found {
		findable[pinnedItemPrefix+item] = true
	}
	return findable, nil
}

func (reader eventReader) projectPins(event model.Event, fields map[string]json.RawMessage) (bool, error) {
	mark, err := pinsOfMark(event)
	if err != nil || reader.pinner != "" && model.CanonicalLogin(mark.Login) == reader.pinner {
		return false, err
	}
	kept := slices.DeleteFunc(slices.Clone(mark.State.Dismissed), func(pin string) bool { return !reader.pins[pin] })
	if len(kept) == len(mark.State.Dismissed) {
		return false, nil
	}
	var state map[string]json.RawMessage
	if err := json.Unmarshal(fields["state"], &state); err != nil {
		return false, err
	}
	if state["dismissed"], err = json.Marshal(kept); err != nil {
		return false, err
	}
	fields["state"], err = contracts.EncodeInStoredOrder(fields["state"], state)
	return true, err
}
