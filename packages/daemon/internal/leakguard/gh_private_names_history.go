package leakguard

import (
	"net/url"
	"path"
	"strconv"
	"strings"
)

const ghCreateCommitOnBranch = "createCommitOnBranch"

// privateNamesHistoryContent adds the decoded bytes of a scoped contents or blob write.
// Other records, including blobs sent as plain text, are already collected by GhCall.
func privateNamesHistoryContent(api *GhAPIRequest, stdin *string, files map[string]string) ([]Record, error) {
	if api == nil {
		return nil, unreadablePrivateHistoryContent()
	}
	endpoint, err := url.Parse(api.Endpoint)
	if err != nil || ghAPIPlaceholder.MatchString(endpoint.RawQuery) {
		return nil, unreadablePrivateHistoryContent()
	}
	parts := strings.SplitN(strings.TrimPrefix(path.Clean("/"+endpoint.Path), "/"), "/", 4)
	if len(parts) != 4 {
		return nil, unreadablePrivateHistoryContent()
	}
	blob := strings.EqualFold(parts[3], "git/blobs")
	resource, filePath, _ := strings.Cut(parts[3], "/")
	if !blob && (!strings.EqualFold(resource, "contents") || filePath == "") {
		return nil, unreadablePrivateHistoryContent()
	}

	type parameter struct {
		text string
		seen bool
	}
	var content, encoding parameter
	param := func(name string) *parameter {
		switch {
		case strings.EqualFold(name, "content"):
			return &content
		case blob && strings.EqualFold(name, "encoding"):
			return &encoding
		default:
			return nil
		}
	}
	lookup := func(key string) (*parameter, bool) {
		if p := param(key); p != nil {
			return p, !p.seen
		}
		// For --input, gh turns field maps into URL parameters and discards parent keys.
		// Do not let a bracketed key introduce a second interpretation of either parameter.
		if strings.ContainsAny(key, "[]") {
			for part := range strings.FieldsFuncSeq(key, func(r rune) bool { return r == '[' || r == ']' }) {
				if param(part) != nil {
					return nil, false
				}
			}
		}
		return nil, true
	}

	for pair := range strings.SplitSeq(endpoint.RawQuery, "&") {
		key, raw, _ := strings.Cut(pair, "=")
		key, err := url.QueryUnescape(key)
		if err != nil {
			return nil, unreadablePrivateHistoryContent()
		}
		p, ok := lookup(key)
		if !ok {
			return nil, unreadablePrivateHistoryContent()
		}
		if p != nil {
			text, err := url.QueryUnescape(raw)
			if err != nil {
				return nil, unreadablePrivateHistoryContent()
			}
			*p = parameter{text: text, seen: true}
		}
	}

	usedStdin := api.Input == "-"
	for field, typed := range api.fields {
		key, text, valued := strings.Cut(field, "=")
		file, fromFile := strings.CutPrefix(text, "@")
		fromFile = typed && fromFile
		if fromFile && file == "-" {
			if usedStdin {
				return nil, unreadablePrivateHistoryContent()
			}
			usedStdin = true
		}
		p, ok := lookup(key)
		if !ok || (p != nil && !valued) {
			return nil, unreadablePrivateHistoryContent()
		}
		if p == nil {
			continue
		}
		if fromFile {
			text, ok = privateGraphQLInput(file, stdin, files)
			if !ok {
				return nil, unreadablePrivateHistoryContent()
			}
		} else if typed {
			if ghAPIPlaceholder.MatchString(text) {
				return nil, unreadablePrivateHistoryContent()
			}
			// gh preserves the type in JSON but formats typed scalars in the URL.
			n, parseErr := strconv.Atoi(text)
			if parseErr == nil || text == "true" || text == "false" || text == "null" {
				if api.Input == "" && !strings.EqualFold(api.Method, "GET") {
					return nil, unreadablePrivateHistoryContent()
				}
				if parseErr == nil {
					text = strconv.Itoa(n)
				} else if text == "null" {
					text = ""
				}
			}
		}
		*p = parameter{text: text, seen: true}
	}

	if api.Input != "" {
		text, ok := privateGraphQLInput(api.Input, stdin, files)
		if !ok {
			return nil, unreadablePrivateHistoryContent()
		}
		fields, ok := privateGraphQLJSON(text)
		if !ok {
			return nil, unreadablePrivateHistoryContent()
		}
		for key, value := range fields {
			p, ok := lookup(key)
			if !ok {
				return nil, unreadablePrivateHistoryContent()
			}
			if p != nil {
				text, ok := value.(string)
				if !ok {
					return nil, unreadablePrivateHistoryContent()
				}
				*p = parameter{text: text, seen: true}
			}
		}
	}

	if content.text == "" || (blob && !strings.EqualFold(strings.TrimSpace(encoding.text), "base64")) {
		return nil, nil
	}
	decoded, err := decodePrivateHistoryText(content.text)
	if err != nil {
		return nil, unreadablePrivateHistoryContent()
	}
	return []Record{{Label: "the gh call's decoded history content", Text: decoded}}, nil
}

func (op ghPrivateOperation) commitAdditions(variables map[string]any, unprovenVariables bool) ([]Record, error) {
	var records []Record
	ok := op.visitFields(variables, func(field string, args map[string]any) bool {
		if field != ghCreateCommitOnBranch {
			return true
		}
		if unprovenVariables {
			return false
		}
		input, ok := args["input"].(map[string]any)
		if !ok {
			return false
		}
		var changes map[string]any
		switch value := input["fileChanges"].(type) {
		case nil, ghMissingGraphQLVariable:
			return true
		case map[string]any:
			changes = value
		default:
			return false
		}
		var additions []any
		switch value := changes["additions"].(type) {
		case nil, ghMissingGraphQLVariable:
			return true
		case []any:
			additions = value
		case map[string]any:
			// GraphQL also accepts a single input object for a list.
			additions = []any{value}
		default:
			return false
		}
		for _, addition := range additions {
			file, _ := addition.(map[string]any)
			encoded, ok := file["contents"].(string)
			if !ok {
				return false
			}
			if encoded == "" {
				continue
			}
			text, err := decodePrivateHistoryText(encoded)
			if err != nil {
				return false
			}
			records = append(records, Record{Label: "the gh call's decoded commit addition", Text: text})
		}
		return true
	})
	if !ok {
		return nil, unreadablePrivateHistoryContent()
	}
	return records, nil
}

func unreadablePrivateHistoryContent() error {
	return &SetupFailure{
		What: WhatGhCall,
		Why:  "cannot read the history content for the Legion private-name scan (redacted). Give each parameter once. Use a JSON object with --input. Use standard base64 for encoded content",
	}
}
