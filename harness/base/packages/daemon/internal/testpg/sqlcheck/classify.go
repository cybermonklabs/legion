package sqlcheck

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"sync"
)

var keyColumns = []string{"key", "issue", "tree", "token", "claim", "claim_token", "id", "issue_key", "artifact_id", "issue_release_id"}

var classedMu sync.Mutex

var classed = map[string]class{}

type class struct {
	read bool
	err  error
}

func isProjectRead(text string) (bool, error) {
	s := loaded.Load()
	if s == nil {
		return false, errNotLoaded
	}
	classedMu.Lock()
	defer classedMu.Unlock()
	if known, ok := classed[text]; ok {
		return known.read, known.err
	}
	read, err := classify(text, nil, "", s, nil)
	classed[text] = class{read, err}
	return read, err
}

type parameters map[string]bool

const positional = "$"

func classify(text string, arguments parameters, sqlFunction string, s *schema, expanded []string) (bool, error) {
	tree, err := parseJSON(text)
	if err != nil {
		return false, err
	}
	var parsed struct {
		Stmts []struct {
			Stmt map[string]any `json:"stmt"`
		} `json:"stmts"`
	}
	if err := json.Unmarshal([]byte(tree), &parsed); err != nil {
		return false, err
	}
	for _, statement := range parsed.Stmts {
		params := arguments
		if sqlFunction != "" {
			params = unhidden(statement.Stmt, arguments, sqlFunction, s)
		}
		j, err := judgeStatement(statement.Stmt, &scope{s: s, params: params, expanded: expanded}, false)
		if j.read || err != nil {
			return j.read, err
		}
	}
	return false, nil
}

func namesTable(node any, tables map[string]bool) bool {
	switch typed := node.(type) {
	case []any:
		return slices.ContainsFunc(typed, func(item any) bool { return namesTable(item, tables) })
	case map[string]any:
		if name, ok := typed["relname"].(string); ok && (tables == nil || tables[name]) {
			return true
		}
		for _, value := range typed {
			if namesTable(value, tables) {
				return true
			}
		}
	}
	return false
}

type statementKeys struct {
	column, repo, repoPart bool
}

func (k statementKeys) bound() bool {
	return k.column || (k.repo && k.repoPart)
}

func (k statementKeys) and(other statementKeys) statementKeys {
	return statementKeys{k.column || other.column, k.repo || other.repo, k.repoPart || other.repoPart}
}

func (k statementKeys) or(other statementKeys) statementKeys {
	if k.bound() && other.bound() {
		return statementKeys{column: true}
	}
	return statementKeys{k.column && other.column, k.repo && other.repo, k.repoPart && other.repoPart}
}

func isParameter(node any, params parameters) bool {
	typed, _ := node.(map[string]any)
	if ref, ok := typed["ParamRef"].(map[string]any); ok {
		number, _ := ref["number"].(float64)
		return !params[positional] || params["$"+strconv.Itoa(int(number))]
	}
	if column, ok := typed["ColumnRef"].(map[string]any); ok {
		fields := nodeNames(column["fields"])
		return len(fields) != 0 && (params[strings.Join(fields, ".")] || (len(fields) == 2 && params[fields[0]+".*"]))
	}
	if cast, ok := typed["TypeCast"].(map[string]any); ok {
		return isParameter(cast["arg"], params)
	}
	if call, ok := typed["FuncCall"].(map[string]any); ok {
		args, _ := call["args"].([]any)
		return len(args) == 1 && lastName(call["funcname"]) == "lower" && isParameter(args[0], params)
	}
	return false
}

func lastName(node any) string {
	names := nodeNames(node)
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1]
}

func asMap(node any) map[string]any {
	typed, _ := node.(map[string]any)
	return typed
}

func nodeNames(node any) []string {
	items, _ := node.([]any)
	var names []string
	for _, item := range items {
		typed, _ := item.(map[string]any)
		if text, ok := typed["String"].(map[string]any); ok {
			if value, ok := text["sval"].(string); ok {
				names = append(names, value)
			}
		}
	}
	return names
}
