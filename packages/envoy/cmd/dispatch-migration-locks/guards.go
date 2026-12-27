package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type guardRefusal struct {
	Guard  int
	Source string
	Reason string
	Remedy string
}

func (r *guardRefusal) Error() string {
	return fmt.Sprintf("guard %d refuses %s: %s; %s", r.Guard, r.Source, r.Reason, r.Remedy)
}

var guardRemedies = [...]string{
	1: "write the work as plain SQL at the migration's top level, outside any routine, branch, loop or exception handler",
	2: "remove the transaction command: the migration runner owns the transaction",
	3: "set lock_timeout and statement_timeout once each with SET or SET LOCAL before other migration statements, in either order",
	4: "write the work as plain SQL at the migration's top level, or as one literal ALTER TABLE or ALTER ROLE that takes values through %I, %L, or %s from a variable declared integer or bigint, and names a setting only by a literal",
}

const (
	lockTimeout      = "lock_timeout"
	statementTimeout = "statement_timeout"
)

type guardSource string

func (s guardSource) refuse(guard int, format string, args ...any) error {
	return &guardRefusal{Guard: guard, Source: string(s), Reason: fmt.Sprintf(format, args...), Remedy: guardRemedies[guard]}
}

func checkMigrationForm(migration pgmigrate.Migration) error {
	source := guardSource(migration.Name)
	statements, err := source.parse(migration.SQL)
	if err != nil {
		return err
	}
	var leadingTimeout string
	for i, statement := range statements {
		if err := source.checkEmbeddingTruncateUse(statement); err != nil {
			return err
		}
		setting := statement.node.GetVariableSetStmt()
		if isRequestTimeout(setting.GetName()) && setting.GetKind() == pg_query.VariableSetKind_VAR_SET_VALUE &&
			(i == 0 || i == 1 && leadingTimeout != "" && !strings.EqualFold(leadingTimeout, setting.GetName())) {
			leadingTimeout = setting.GetName()
			continue
		}
		if err := source.check(statement); err != nil {
			return err
		}
	}
	return nil
}

type sqlStatement struct {
	text string
	node *pg_query.Node
}

func (s guardSource) parse(text string) ([]sqlStatement, error) {
	if err := s.checkSettingCalls(text); err != nil {
		return nil, err
	}
	tree, err := pgquery.Parse(text)
	if err != nil {
		return nil, s.refuse(1, "the parser cannot read its SQL: %v", err)
	}
	var statements []sqlStatement
	for _, raw := range tree.GetStmts() {
		if raw.GetStmt().GetNode() == nil {
			return nil, s.refuse(1, "the parser gives no form for one of its statements")
		}
		from, to := int(raw.GetStmtLocation()), len(text)
		if raw.GetStmtLen() > 0 {
			to = from + int(raw.GetStmtLen())
		}
		statements = append(statements, sqlStatement{text: text[from:to], node: raw.GetStmt()})
	}
	return statements, nil
}

func (s guardSource) words(text string) ([]string, error) {
	scan, err := pgquery.Scan(text)
	if err != nil {
		return nil, s.refuse(1, "the scanner cannot read its SQL: %v", err)
	}
	var words []string
	for _, token := range scan.GetTokens() {
		if kind := token.GetToken(); kind != pg_query.Token_SQL_COMMENT && kind != pg_query.Token_C_COMMENT {
			words = append(words, strings.ToLower(text[token.GetStart():token.GetEnd()]))
		}
	}
	return words, nil
}

func (s guardSource) checkSettingCalls(text string) error {
	words, err := s.words(text)
	if err != nil {
		return err
	}
	for i, word := range words {
		if strings.Trim(word, `"`) != "set_config" || i+1 == len(words) || words[i+1] != "(" {
			continue
		}
		arguments := words[i+2:]
		if len(arguments) < 2 || !strings.HasPrefix(arguments[0], "'") || strings.Count(arguments[0], "'") != 2 || (arguments[1] != "," && arguments[1] != "::") {
			return s.refuse(3, "its set_config setting name is not a plain literal and can select lock_timeout or statement_timeout")
		}
		if arguments[0] == "'"+lockTimeout+"'" || arguments[0] == "'"+statementTimeout+"'" {
			return s.refuse(3, "it changes lock_timeout or statement_timeout with set_config")
		}
	}
	return nil
}

func (s guardSource) check(statement sqlStatement) error {
	switch form := statement.node.GetNode().(type) {
	case *pg_query.Node_TransactionStmt:
		return s.refuse(2, "it runs a transaction command")
	case *pg_query.Node_VariableSetStmt:
		return s.checkSetting(form.VariableSetStmt, false)
	case *pg_query.Node_AlterRoleSetStmt:
		return s.checkSetting(form.AlterRoleSetStmt.GetSetstmt(), true)
	case *pg_query.Node_AlterDatabaseSetStmt:
		return s.checkSetting(form.AlterDatabaseSetStmt.GetSetstmt(), true)
	case *pg_query.Node_AlterSystemStmt:
		return s.checkSetting(form.AlterSystemStmt.GetSetstmt(), true)
	case *pg_query.Node_DiscardStmt:
		if form.DiscardStmt.GetTarget() == pg_query.DiscardMode_DISCARD_ALL {
			return s.refuse(3, "it resets lock_timeout and statement_timeout with DISCARD ALL")
		}
	case *pg_query.Node_UpdateStmt:
		if form.UpdateStmt.GetRelation().GetRelname() == "pg_settings" {
			return s.refuse(3, "it updates pg_settings, which can set lock_timeout or statement_timeout")
		}
	case *pg_query.Node_CreateFunctionStmt:
		var name []string
		for _, part := range form.CreateFunctionStmt.GetFuncname() {
			name = append(name, part.GetString_().GetSval())
		}
		return (s + guardSource(", routine "+strings.Join(name, "."))).checkRoutine(statement.text, form.CreateFunctionStmt)
	case *pg_query.Node_DoStmt:
		language, body := routineBody(form.DoStmt.GetArgs())
		if language != "" && language != "plpgsql" {
			return s.refuse(1, "its DO block is in language %q, which the guards cannot read", language)
		}
		return (s + ", DO block").checkPLpgSQL(statement.text, body, false)
	}
	return nil
}

func isRequestTimeout(name string) bool {
	return strings.EqualFold(name, lockTimeout) || strings.EqualFold(name, statementTimeout)
}

func (s guardSource) checkSetting(setting *pg_query.VariableSetStmt, futureSessions bool) error {
	switch {
	case setting.GetKind() == pg_query.VariableSetKind_VAR_SET_MULTI:
		return s.refuse(2, "it runs SET %s", setting.GetName())
	case setting.GetKind() == pg_query.VariableSetKind_VAR_RESET_ALL:
		return s.refuse(3, "it resets lock_timeout and statement_timeout with RESET ALL")
	case isRequestTimeout(setting.GetName()) && (!futureSessions || strings.EqualFold(setting.GetName(), lockTimeout)):
		return s.refuse(3, "it changes %s outside the migration's leading SET or SET LOCAL pair for lock_timeout and statement_timeout", setting.GetName())
	}
	return nil
}

func (s guardSource) checkRoutine(text string, routine *pg_query.CreateFunctionStmt) error {
	if body := routine.GetSqlBody(); body != nil {
		return s.checkBody(standardBody(body), true)
	}
	language, body := routineBody(routine.GetOptions())
	switch language {
	case "plpgsql":
		return s.checkPLpgSQL(text, body, true)
	case "sql":
		statements, err := s.parse(body)
		if err != nil {
			return err
		}
		return s.checkBody(statements, true)
	}
	return s.refuse(1, "its body is in language %q, which the guards cannot read", language)
}

func routineBody(options []*pg_query.Node) (language, body string) {
	for _, option := range options {
		argument := option.GetDefElem().GetArg()
		switch option.GetDefElem().GetDefname() {
		case "language":
			language = argument.GetString_().GetSval()
		case "as":
			if items := argument.GetList().GetItems(); len(items) > 0 {
				argument = items[0]
			}
			body = argument.GetString_().GetSval()
		}
	}
	return language, body
}

func standardBody(body *pg_query.Node) []sqlStatement {
	list := body.GetList()
	if list == nil {
		return []sqlStatement{{node: body}}
	}
	var statements []sqlStatement
	for _, item := range list.GetItems() {
		statements = append(statements, standardBody(item)...)
	}
	return statements
}

func (s guardSource) checkBody(statements []sqlStatement, concealed bool) error {
	for _, statement := range statements {
		if err := s.check(statement); err != nil {
			return err
		}
		if form := unlistedForm(statement.node); concealed && form != "" {
			return s.refuse(1, "it holds %s, which the migration can leave unrun; such a body may hold only SELECT, INSERT, UPDATE, DELETE, MERGE and VALUES", form)
		}
	}
	return nil
}

func unlistedForm(node *pg_query.Node) string {
	switch form := node.GetNode().(type) {
	case *pg_query.Node_InsertStmt, *pg_query.Node_UpdateStmt, *pg_query.Node_DeleteStmt, *pg_query.Node_MergeStmt, *pg_query.Node_ReturnStmt:
		return ""
	case *pg_query.Node_SelectStmt:
		first := form.SelectStmt
		for first.GetLarg() != nil {
			first = first.GetLarg()
		}
		if first.GetIntoClause() != nil {
			return "SELECT INTO, which creates a table"
		}
		return ""
	default:
		return strings.TrimPrefix(fmt.Sprintf("%T", form), "*pg_query.Node_")
	}
}

var rowtypeVariable = regexp.MustCompile(`(?i)\b(?:\w+\.)*\w+\s*%\s*rowtype\s*;`)

func (s guardSource) checkPLpgSQL(text, body string, concealed bool) error {
	if err := s.checkSettingCalls(body); err != nil {
		return err
	}
	tree, err := pgquery.ParsePlPgSqlToJSON(rowtypeVariable.ReplaceAllString(text, "record;"))
	if err != nil {
		return s.refuse(1, "the parser cannot read its PL/pgSQL body: %v", err)
	}
	var functions []any
	if err := json.Unmarshal([]byte(tree), &functions); err != nil || len(functions) != 1 {
		return s.refuse(1, "the parser gives %d PL/pgSQL bodies for it, want one (decode error: %v)", len(functions), err)
	}
	read := plpgsqlBody{integers: map[string]bool{}}
	read.visit(functions[0])
	concealed = concealed || read.branches
	switch {
	case read.unknown != "":
		return s.refuse(1, "it holds %s, which the guards do not know", read.unknown)
	case read.transaction:
		return s.refuse(2, "it runs COMMIT or ROLLBACK")
	case concealed && len(read.dynamic) > 0:
		return s.refuse(1, "it runs dynamic SQL, which the migration can leave unrun")
	}
	var statements []sqlStatement
	for _, query := range read.queries {
		parsed, err := s.parse(query)
		if err != nil {
			return err
		}
		if len(parsed) != 1 {
			return s.refuse(1, "the parser reads %d statements in one PL/pgSQL statement", len(parsed))
		}
		statements = append(statements, parsed...)
	}
	for _, expression := range read.dynamic {
		parsed, err := s.parseDynamic(expression, read.integers)
		if err != nil {
			return err
		}
		statements = append(statements, parsed...)
	}
	return s.checkBody(statements, concealed)
}

type plpgsqlBody struct {
	queries     []string
	dynamic     []string
	branches    bool
	transaction bool
	unknown     string
	integers    map[string]bool
}

func (b *plpgsqlBody) visit(value any) {
	switch value := value.(type) {
	case []any:
		for _, item := range value {
			b.visit(item)
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(value)) {
			b.note(key, value[key])
			b.visit(value[key])
		}
	}
}

func (b *plpgsqlBody) note(key string, value any) {
	fields, _ := value.(map[string]any)
	switch key {
	case "PLpgSQL_expr":
		if mode, _ := fields["parseMode"].(float64); mode == 0 {
			query, _ := fields["query"].(string)
			b.queries = append(b.queries, query)
		}
	case "PLpgSQL_var", "PLpgSQL_rec":
		name, _ := fields["refname"].(string)
		datatype, _ := fields["datatype"].(map[string]any)
		written, _ := datatype["PLpgSQL_type"].(map[string]any)
		typeName, _ := written["typname"].(string)
		typeName = strings.ToLower(strings.TrimSpace(typeName))
		earlier, repeated := b.integers[name]
		b.integers[name] = (typeName == "integer" || typeName == "bigint") && (earlier || !repeated)
	case "dynquery":
		b.dynamic = append(b.dynamic, expressionText(value))
	case "PLpgSQL_stmt_dynexecute":
		b.dynamic = append(b.dynamic, expressionText(fields["query"]))
	case "PLpgSQL_stmt_dynfors":
		b.dynamic = append(b.dynamic, expressionText(fields["query"]))
		b.branches = true
	case "exceptions", "PLpgSQL_stmt_if", "PLpgSQL_stmt_case", "PLpgSQL_stmt_loop", "PLpgSQL_stmt_while", "PLpgSQL_stmt_fori",
		"PLpgSQL_stmt_fors", "PLpgSQL_stmt_forc", "PLpgSQL_stmt_foreach_a", "PLpgSQL_stmt_exit":
		b.branches = true
	case "PLpgSQL_stmt_commit", "PLpgSQL_stmt_rollback":
		b.transaction = true
	case "PLpgSQL_stmt_block", "PLpgSQL_stmt_assign", "PLpgSQL_stmt_return", "PLpgSQL_stmt_return_next", "PLpgSQL_stmt_return_query",
		"PLpgSQL_stmt_raise", "PLpgSQL_stmt_assert", "PLpgSQL_stmt_execsql", "PLpgSQL_stmt_getdiag", "PLpgSQL_stmt_open",
		"PLpgSQL_stmt_fetch", "PLpgSQL_stmt_close", "PLpgSQL_stmt_perform", "PLpgSQL_stmt_call":
	default:
		if strings.HasPrefix(key, "PLpgSQL_stmt_") {
			b.unknown = key
		}
	}
}

func expressionText(value any) string {
	node, _ := value.(map[string]any)
	fields, _ := node["PLpgSQL_expr"].(map[string]any)
	text, _ := fields["query"].(string)
	return text
}

var (
	formatSpecifier = regexp.MustCompile(`%.?`)
	dynamicAlter    = regexp.MustCompile(`(?i)^\s*alter\s+(?:table|role)\s`)
)

const computedName = "guarded_computed_name"

func (s guardSource) parseDynamic(expression string, integers map[string]bool) ([]sqlStatement, error) {
	if strings.Contains(strings.ToLower(expression), lockTimeout) {
		return nil, s.refuse(4, "its dynamic SQL names lock_timeout")
	}
	selected, err := s.parse("select " + expression)
	if err != nil {
		return nil, err
	}
	var value *pg_query.Node
	if len(selected) == 1 {
		if targets := selected[0].node.GetSelectStmt().GetTargetList(); len(targets) == 1 {
			value = targets[0].GetResTarget().GetVal()
		}
	}
	template, formatted := value.GetAConst().GetSval(), false
	var arguments []*pg_query.Node
	if call := value.GetFuncCall(); len(call.GetArgs()) > 0 {
		if name := call.GetFuncname(); name[len(name)-1].GetString_().GetSval() == "format" {
			template, arguments, formatted = call.GetArgs()[0].GetAConst().GetSval(), call.GetArgs()[1:], true
		}
	}
	if template == nil {
		return nil, s.refuse(4, "its dynamic SQL is neither a literal nor a format call with a literal template")
	}
	text := template.GetSval()
	if formatted {
		used, admitted := 0, true
		text = formatSpecifier.ReplaceAllStringFunc(text, func(specifier string) string {
			var argument *pg_query.Node
			if used < len(arguments) {
				argument = arguments[used]
			}
			used++
			switch {
			case specifier == "%I" && argument.GetAConst().GetSval() == nil:
				return computedName
			case specifier == "%I":
				return "guarded"
			case specifier == "%L":
				return "'guarded'"
			case specifier == "%s" && integers[variableName(argument)]:
				return "0"
			}
			admitted = false
			return specifier
		})
		if !admitted || used != len(arguments) {
			return nil, s.refuse(4, "its format template takes a value other than through %%I, %%L, or %%s from a variable declared integer or bigint")
		}
	}
	statements, err := s.parse(text)
	if err != nil || len(statements) != 1 || !dynamicAlter.MatchString(text) {
		return nil, s.refuse(4, "its dynamic SQL is not one readable ALTER TABLE or ALTER ROLE statement")
	}
	if setting := statements[0].node.GetAlterRoleSetStmt().GetSetstmt(); strings.Contains(setting.GetName(), computedName) {
		return nil, s.refuse(4, "its ALTER ROLE takes the name of a setting from something other than a literal")
	}
	return statements, nil
}

func variableName(node *pg_query.Node) string {
	fields := node.GetColumnRef().GetFields()
	if len(fields) != 1 {
		return ""
	}
	return fields[0].GetString_().GetSval()
}
