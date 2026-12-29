package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
)

// goingSettingOperation names, for each field a setting row changes, the operation that wrote
// it. One field belongs to one operation, so the fields a landing recorded say which route
// puts them back.
var goingSettingOperation = map[string]string{
	"default_assignee":   "dispatch_project_update",
	"default_repository": "dispatch_project_update",
	"proven_sessions":    "dispatch_project_update",
	"owner":              "dispatch_project_access",
	"visibility":         "dispatch_project_access",
	"listed":             "dispatch_project_member",
	"member_kind":        "dispatch_member_kind",
	"legion_daemon":      "dispatch_legion_daemon",
}

// goingSettingVisible answers whether the person running the Undo still reads the record a
// setting row changed.
func goingSettingVisible(ctx context.Context, reader *planBackend, effect *goingplan.Effect) error {
	if effect.Person != "" {
		if _, err := reader.personMembership(ctx, effect.Person); err != nil {
			return err
		}
	}
	if operationOfSetting(effect.Fields) == "dispatch_member_kind" {
		return nil
	}
	_, err := reader.project(ctx, effect.Item)
	return err
}

func operationOfSetting(fields []string) string {
	named := ""
	for _, field := range fields {
		operation, known := goingSettingOperation[field]
		if !known || (named != "" && operation != named) {
			return ""
		}
		named = operation
	}
	return named
}

// prepareGoingSettingUndo builds the call that puts a setting row's change back, through the
// same route a person would use. A value somebody else has changed since is kept as it stands
// and named in the receipt, never written over.
func (s *server) prepareGoingSettingUndo(ctx context.Context, reader *planBackend, effect *goingplan.Effect,
	line *goingplan.UndoLine) (goingplan.Call, *goingRouteMutation, error) {
	m := &goingRouteMutation{item: effect.Item, fields: effect.Fields}
	operation := operationOfSetting(effect.Fields)
	if operation == "" {
		return goingplan.Call{}, nil, errGoingMutation
	}
	now, err := reader.settingValues(ctx, operation, effect.Item, effect.Person)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	body := map[string]json.RawMessage{}
	for _, field := range effect.Fields {
		if !goingplan.SameValue(now[field], effect.After[field]) {
			line.Fields = append(line.Fields, keptGoingField(field, nil))
			continue
		}
		line.Fields = append(line.Fields, undoneGoingField(field))
		body[field] = effect.Before[field]
	}
	if len(body) == 0 {
		return goingplan.Call{}, m, nil
	}
	m.settingBefore = now
	call, err := goingSettingUndoCall(operation, effect, body)
	if err != nil {
		return goingplan.Call{}, nil, err
	}
	return call, m, nil
}

func goingSettingUndoCall(operation string, effect *goingplan.Effect, body map[string]json.RawMessage) (goingplan.Call, error) {
	if operation == "dispatch_project_member" {
		var listed bool
		if err := json.Unmarshal(body["listed"], &listed); err != nil {
			return goingplan.Call{}, errGoingMutation
		}
		method := http.MethodDelete
		if listed {
			method = http.MethodPut
		}
		return goingplan.Call{Method: method, Path: "/api/v2/projects/" + url.PathEscape(effect.Item) +
			"/access/persons/" + url.PathEscape(effect.Person)}, nil
	}
	if operation == "dispatch_legion_daemon" {
		var stateURL string
		if err := json.Unmarshal(body["legion_daemon"], &stateURL); err != nil {
			return goingplan.Call{}, errGoingMutation
		}
		path := "/api/v2/projects/" + url.PathEscape(effect.Item) + "/legion/daemon"
		if stateURL == "" {
			return goingplan.Call{Method: http.MethodDelete, Path: path}, nil
		}
		sent, err := json.Marshal(map[string]string{"state_url": stateURL})
		if err != nil {
			return goingplan.Call{}, err
		}
		return goingplan.Call{Method: http.MethodPut, Path: path, Body: sent}, nil
	}
	tool, bound := goingtools.Lookup(operation)
	if !bound || len(tool.Routes) == 0 || len(tool.Routes[0].UndoRoutes) == 0 {
		return goingplan.Call{}, errGoingMutation
	}
	method, pattern, cut := strings.Cut(tool.Routes[0].UndoRoutes[0], " ")
	if !cut {
		return goingplan.Call{}, errGoingMutation
	}
	path := strings.ReplaceAll(pattern, "{key}", url.PathEscape(effect.Item))
	path = strings.ReplaceAll(path, "{email}", url.PathEscape(effect.Item))
	if strings.ContainsAny(path, "{}") {
		return goingplan.Call{}, errGoingMutation
	}
	sent, err := json.Marshal(body)
	if err != nil {
		return goingplan.Call{}, err
	}
	return goingplan.Call{Method: method, Path: path, Body: sent}, nil
}

// settingValues reads, through the person's own visibility, the values a setting row's fields
// name as they stand now.
func (b *planBackend) settingValues(ctx context.Context, operation, item, person string) (map[string]json.RawMessage, error) {
	if operation == "dispatch_member_kind" {
		raw, err := b.personMembership(ctx, item)
		if err != nil {
			return nil, err
		}
		var read goingPersonMembership
		if err := json.Unmarshal(raw, &read); err != nil {
			return nil, err
		}
		return goingMemberValues(read.MemberKind), nil
	}
	raw, err := b.projectSettings(ctx, item)
	if err != nil {
		return nil, err
	}
	var read goingProjectSettings
	if err := json.Unmarshal(raw, &read); err != nil {
		return nil, err
	}
	values := map[string]json.RawMessage{
		"default_assignee":   goingValue(read.DefaultAssignee),
		"default_repository": goingValue(read.DefaultRepository),
		"proven_sessions":    goingValue(read.ProvenSessions),
		"owner":              goingValue(read.Owner),
		"visibility":         goingValue(read.Visibility),
		"listed":             goingValue(person != "" && containsLogin(read.People, person)),
		"legion_daemon":      goingValue(read.LegionStateURL),
	}
	return values, nil
}

func containsLogin(people []string, person string) bool {
	for _, listed := range people {
		if listed == person {
			return true
		}
	}
	return false
}
