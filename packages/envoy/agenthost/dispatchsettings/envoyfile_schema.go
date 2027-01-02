package dispatchsettings

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	httpURLMessage  = "must be an http or https URL"
	notEmptyMessage = "must not be empty"
)

type schemaIssue struct {
	path         []string
	message      string
	unrecognized []string
}

type fieldKind int

const (
	booleanField fieldKind = iota
	urlField
	stringField
	stringsField
)

type sectionField struct {
	key  string
	kind fieldKind
}

var dispatchFields = []sectionField{
	{"enabled", booleanField},
	{"serverUrl", urlField},
	{"token", stringField},
}

var envoyFields = []sectionField{
	{"enabled", booleanField},
	{"url", urlField},
	{"natsUrls", stringsField},
	{"nativeNatsUrls", stringsField},
	{"token", stringField},
	{"natsSeed", stringField},
	{"natsAuth", stringField},
	{"inbound", stringField},
}

func zodParsedType(value any) string {
	switch value.(type) {
	case nil:
		return "null"
	case bool:
		return "boolean"
	case json.Number, float64:
		return "number"
	case string:
		return "string"
	case []any:
		return "array"
	default:
		return "object"
	}
}

func invalidType(path []string, expected string, value any) *schemaIssue {
	return &schemaIssue{path: path, message: "Invalid input: expected " + expected + ", received " + zodParsedType(value)}
}

func zodHTTPURL(value string) (string, bool) {
	trimmed := hookkit.TrimJS(value)
	url, err := hookkit.ParseURL(trimmed, nil)
	if err != nil {
		return trimmed, false
	}
	protocol := url.Protocol()
	return trimmed, protocol == "http:" || protocol == "https:"
}

func appendPath(path []string, key string) []string {
	return append(append([]string{}, path...), key)
}

func fieldIssue(path []string, kind fieldKind, value any) *schemaIssue {
	switch kind {
	case booleanField:
		if _, ok := value.(bool); !ok {
			return invalidType(path, "boolean", value)
		}
	case stringField:
		if _, ok := value.(string); !ok {
			return invalidType(path, "string", value)
		}
	case urlField:
		text, ok := value.(string)
		if !ok {
			return &schemaIssue{path: path, message: httpURLMessage}
		}
		if _, ok := zodHTTPURL(text); !ok {
			return &schemaIssue{path: path, message: httpURLMessage}
		}
	case stringsField:
		items, ok := value.([]any)
		if !ok {
			return invalidType(path, "array", value)
		}
		for i, item := range items {
			text, ok := item.(string)
			if !ok {
				return invalidType(appendPath(path, strconv.Itoa(i)), "string", item)
			}
			if hookkit.TrimJS(text) == "" {
				return &schemaIssue{path: appendPath(path, strconv.Itoa(i)), message: notEmptyMessage}
			}
		}
	}
	return nil
}

func sectionIssue(section string, value any, fields []sectionField) *schemaIssue {
	path := []string{section}
	object, ok := value.(hookkit.Object)
	if !ok {
		return invalidType(path, "object", value)
	}
	known := map[string]bool{}
	for _, field := range fields {
		known[field.key] = true
		if item, has := object.Get(field.key); has {
			if issue := fieldIssue(appendPath(path, field.key), field.kind, item); issue != nil {
				return issue
			}
		}
	}
	unrecognized := []string{}
	for _, field := range object {
		if !known[field.Key] {
			unrecognized = append(unrecognized, field.Key)
		}
	}
	if len(unrecognized) > 0 {
		return &schemaIssue{path: path, unrecognized: unrecognized}
	}
	return nil
}

func fileSchemaIssue(value any, checkout bool) *schemaIssue {
	object, ok := value.(hookkit.Object)
	if !ok {
		return invalidType(nil, "object", value)
	}
	if item, has := object.Get("$schema"); has {
		if issue := fieldIssue([]string{"$schema"}, stringField, item); issue != nil {
			return issue
		}
	}
	if item, has := object.Get("dispatch"); has {
		if issue := sectionIssue("dispatch", item, dispatchFields); issue != nil {
			return issue
		}
	}
	if item, has := object.Get("envoy"); has && !checkout {
		if issue := sectionIssue("envoy", item, envoyFields); issue != nil {
			return issue
		}
	}
	return nil
}

func describeSchemaIssue(filePath string, issue *schemaIssue) string {
	where := strings.Join(issue.path, ".")
	if issue.unrecognized != nil {
		keys := make([]string, len(issue.unrecognized))
		for i, key := range issue.unrecognized {
			keys[i] = where + "." + key
		}
		return filePath + ": unrecognized " + where + " key(s): " + strings.Join(keys, ", ")
	}
	return filePath + ": " + where + ": " + issue.message
}

func dispatchSectionOf(value any) dispatchSection {
	object, _ := value.(hookkit.Object)
	section, _ := object.Get("dispatch")
	fields, _ := section.(hookkit.Object)
	out := dispatchSection{}
	if item, ok := fields.Get("enabled"); ok {
		enabled, _ := item.(bool)
		out.Enabled = &enabled
	}
	if item, ok := fields.Get("serverUrl"); ok {
		text, _ := item.(string)
		trimmed, _ := zodHTTPURL(text)
		out.ServerURL = &trimmed
	}
	if item, ok := fields.Get("token"); ok {
		text, _ := item.(string)
		out.Token = &text
	}
	return out
}
