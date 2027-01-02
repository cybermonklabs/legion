package envoysettings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type fileSettings struct {
	found          bool
	enabled        *bool
	url            string
	token          fileValue
	seed           fileValue
	natsURLs       []string
	nativeNatsURLs []string
	inbound        *string
	ignored        []Problem
}

type fileValue struct {
	field string
	set   bool
	value string
}

func (v fileValue) kind() string {
	switch {
	case !v.set:
		return "none"
	case v.value == "":
		return "empty"
	case strings.HasPrefix(v.value, "!"):
		return "command"
	default:
		return "literal"
	}
}

const unrecognizedKey = "Unrecognized key"

var (
	dispatchKeys = []string{"enabled", "serverUrl", "token"}
	envoyKeys    = []string{"enabled", "url", "natsUrls", "nativeNatsUrls", "token", "natsSeed", "natsAuth", "inbound"}
)

func decodeFile(data []byte) (fileSettings, []Problem) {
	file := fileSettings{token: fileValue{field: "envoy.token"}, seed: fileValue{field: "envoy.natsSeed"}}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(data, &top); err != nil {
		return file, []Problem{{Reason: jsonError(data, err)}}
	}
	if top == nil {
		return file, []Problem{{Reason: "Expected object"}}
	}
	var problems []Problem
	if raw, ok := top["$schema"]; ok {
		var schema string
		problems = append(problems, typed("$schema", "string", raw, &schema)...)
	}
	if _, ok := top["natsUrls"]; ok {
		problems = append(problems, Problem{"natsUrls", "no longer read; write it as envoy.natsUrls"})
	}
	if raw, ok := top["dispatch"]; ok {
		problems = append(problems, checkDispatch(raw)...)
	}
	if raw, ok := top["envoy"]; ok {
		problems = append(problems, checkEnvoy(raw, &file)...)
	}
	if slices.ContainsFunc(problems, func(p Problem) bool { return p.Reason != unrecognizedKey }) {
		return fileSettings{}, problems
	}
	file.ignored = problems
	return file, nil
}

func section(name string, raw json.RawMessage, known []string) (map[string]json.RawMessage, []Problem) {
	var members map[string]json.RawMessage
	if isNull(raw) || json.Unmarshal(raw, &members) != nil {
		return nil, []Problem{{name, "Expected object"}}
	}
	var problems []Problem
	for _, key := range slices.Sorted(maps.Keys(members)) {
		if !slices.Contains(known, key) {
			problems = append(problems, Problem{name + "." + key, unrecognizedKey})
		}
	}
	return members, problems
}

func checkDispatch(raw json.RawMessage) []Problem {
	members, problems := section("dispatch", raw, dispatchKeys)
	if members == nil {
		return problems
	}
	if v, ok := members["enabled"]; ok {
		var enabled bool
		problems = append(problems, typed("dispatch.enabled", "boolean", v, &enabled)...)
	}
	if v, ok := members["serverUrl"]; ok {
		_, urlProblems := fileURL("dispatch.serverUrl", v)
		problems = append(problems, urlProblems...)
	}
	if v, ok := members["token"]; ok {
		var token string
		problems = append(problems, typed("dispatch.token", "string", v, &token)...)
	}
	return problems
}

func checkEnvoy(raw json.RawMessage, file *fileSettings) []Problem {
	members, problems := section("envoy", raw, envoyKeys)
	if members == nil {
		return problems
	}
	if v, ok := members["enabled"]; ok {
		var enabled bool
		if p := typed("envoy.enabled", "boolean", v, &enabled); p != nil {
			problems = append(problems, p...)
		} else {
			file.enabled = &enabled
		}
	}
	if v, ok := members["url"]; ok {
		var urlProblems []Problem
		file.url, urlProblems = fileURL("envoy.url", v)
		problems = append(problems, urlProblems...)
	}
	for _, list := range []struct {
		key  string
		urls *[]string
	}{{"natsUrls", &file.natsURLs}, {"nativeNatsUrls", &file.nativeNatsURLs}} {
		v, ok := members[list.key]
		if !ok {
			continue
		}
		problems = append(problems, typed("envoy."+list.key, "string array", v, list.urls)...)
		for i, natsURL := range *list.urls {
			(*list.urls)[i] = trimJSWhitespace(natsURL)
			if (*list.urls)[i] == "" {
				problems = append(problems, Problem{fmt.Sprintf("envoy.%s.%d", list.key, i), "must not be empty"})
			}
		}
	}
	for _, key := range []string{"token", "natsSeed", "natsAuth", "inbound"} {
		v, ok := members[key]
		if !ok {
			continue
		}
		var value string
		if p := typed("envoy."+key, "string", v, &value); p != nil {
			problems = append(problems, p...)
			continue
		}
		switch key {
		case "token":
			file.token.set, file.token.value = true, value
		case "natsSeed":
			file.seed.set, file.seed.value = true, value
		case "inbound":
			file.inbound = &value
		}
	}
	return problems
}

func fileURL(field string, raw json.RawMessage) (string, []Problem) {
	var value string
	if p := typed(field, "string", raw, &value); p != nil {
		return "", p
	}
	value = trimJSWhitespace(value)
	if _, ok := httpOrigin(value); !ok {
		return "", []Problem{{field, "must be an http or https URL"}}
	}
	return value, nil
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

func typed(field, want string, raw json.RawMessage, into any) []Problem {
	if isNull(raw) || json.Unmarshal(raw, into) != nil {
		return []Problem{{field, "Expected " + want}}
	}
	return nil
}

func jsonError(data []byte, err error) string {
	var syntax *json.SyntaxError
	if !errors.As(err, &syntax) {
		return "Expected object"
	}
	before := data[:max(0, min(int(syntax.Offset)-1, len(data)))]
	line := bytes.Count(before, []byte("\n")) + 1
	column := len(before) - bytes.LastIndexByte(before, '\n')
	return fmt.Sprintf("invalid JSON at line %d, column %d", line, column)
}
