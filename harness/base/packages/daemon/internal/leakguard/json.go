package leakguard

import (
	"encoding/json"
	"io"
	"slices"
	"strconv"
	"strings"
)

func jsonBody(record Record, endpoint ghEndpointKind) []Record {
	if endpoint == ghEndpointStoredAsSent {
		return rawAndJSON(record, false)
	}
	if fields, ok := jsonFields(record, endpoint == ghEndpointGraphQL); ok {
		return fields
	}
	return []Record{record}
}

func rawAndJSON(record Record, graphQL bool) []Record {
	decoded, _ := jsonFields(record, graphQL)
	return slices.Insert(decoded, 0, record)
}

func jsonFields(record Record, graphQL bool) ([]Record, bool) {
	decoder := json.NewDecoder(strings.NewReader(record.Text))
	decoder.UseNumber()
	var fields []Record
	base := cutLabel(record.Label)
	var open []jsonOpen
	var path []string
read:
	for {
		token, err := decoder.Token()
		if err != nil {
			return nil, false
		}
		at := path
		if n := len(open); n > 0 {
			inner := &open[n-1]
			switch {
			case token == json.Delim('}') || token == json.Delim(']'):
				open = open[:n-1]
				if len(open) == 0 {
					break read
				}
				path = path[:len(path)-1]
				continue
			case inner.array:
				at = append(path, "["+strconv.Itoa(inner.next)+"]")
				inner.next++
			case inner.member == "":
				name, _ := token.(string)
				inner.member = jqMember(name)
				if name != "" {
					fields = append(fields, Record{Label: jsonLabel(base, append(path, inner.member)) + " (name)", Text: name})
				}
				continue
			default:
				at = append(path, inner.member)
				inner.member = ""
			}
		}
		switch value := token.(type) {
		case json.Delim:
			if len(open) > 0 {
				path = at
			}
			open = append(open, jsonOpen{array: value == '['})
			continue
		case string:
			if value == "" {
				break
			}
			field := Record{Label: jsonLabel(base, at), Text: value}
			if graphQL && len(at) == 1 && at[0] == "."+graphQLQuery {
				fields = append(fields, queryRecords(field)...)
			} else {
				fields = append(fields, field)
			}
		}
		if len(open) == 0 {
			break
		}
	}
	if _, err := decoder.Token(); err != io.EOF {
		return nil, false
	}
	return fields, true
}

type jsonOpen struct {
	array  bool
	next   int
	member string
}

const (
	maxPathSteps         = 8
	pathStepsShownBefore = 2
	pathStepsShownAfter  = 5
	maxStepShown         = 64
)

func jsonLabel(record string, path []string) string {
	var label strings.Builder
	label.WriteString(record)
	label.WriteString(", JSON ")
	if len(path) == 0 {
		label.WriteString(".")
		return label.String()
	}
	if len(path) > maxPathSteps {
		for _, step := range path[:pathStepsShownBefore] {
			label.WriteString(step)
		}
		label.WriteString("…")
		path = path[len(path)-pathStepsShownAfter:]
	}
	for _, step := range path {
		label.WriteString(step)
	}
	return label.String()
}

func jqMember(name string) string {
	bare := name != ""
	for i, c := range name {
		letter := c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z'
		bare = bare && (letter || i > 0 && '0' <= c && c <= '9')
	}
	step := "." + name
	if !bare {
		var quoted strings.Builder
		encoder := json.NewEncoder(&quoted)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(name)
		step = "." + strings.TrimSuffix(quoted.String(), "\n")
	}
	if len(step) > maxStepShown {
		step = step[:runeBack(step, maxStepShown, 0)] + "…"
	}
	return step
}
