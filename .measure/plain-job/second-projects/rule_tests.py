import sys
S=sys.argv[1]+"/internal/dispatch/store/"
def edit(p,pairs):
    s=open(S+p).read()
    for a,b,*n in pairs:
        n=n[0] if n else 1
        assert s.count(a)==n,(p,s.count(a),a[:110]); s=s.replace(a,b)
    open(S+p,"w").write(s)
edit("row_security_message_closure_test.go",[
("""		alphaScalar = `{"project_key":"ALPHA","target_project_key":"ALPHA"}`
		targetAlpha = `{"target_project_keys":["ALPHA"]}`
""","""		targetAlpha = `{"target_project_keys":["ALPHA"]}`
		targetWiden = `{"target_project_keys":["ALPHA","BETA"]}`
"""),
("""and from_id = '` + id + `'`, alpha, alpha, []any{kind, id}},
			child{"refs", kind + " target reference\"""","""and from_id = '` + id + `'`, alpha, widened, []any{kind, id}},
			child{"refs", kind + " target reference\""""),
("""				`where from_kind = 'issue' and to_kind = '` + kind + `' and to_id = '` + id + `'`, alpha, alpha, []any{kind, id}},""",
 """				`where from_kind = 'issue' and to_kind = '` + kind + `' and to_id = '` + id + `'`, alpha, widened, []any{kind, id}},"""),
("targetAlpha, targetAlpha, []any{kind, id}}","targetAlpha, targetWiden, []any{kind, id}}",2),
("alphaScalar, alphaScalar, []any{ref.owner, kind, id}})","alpha, widened, []any{ref.owner, kind, id}})"),
("""			`where from_kind = 'message' and from_id = '` + closureMessage + `' and to_kind = 'issue'`, alpha, alpha, []any{closureMessage}},""",
 """			`where from_kind = 'message' and from_id = '` + closureMessage + `' and to_kind = 'issue'`, alpha, widened, []any{closureMessage}},"""),
("""		where from_kind = 'message' and from_id = $1 and to_kind = 'issue' and to_id = 'ALPHA-1'`, closureMessage),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"],"copied_project_keys":["ALPHA","BETA"]}`)""",
"""		where from_kind = 'message' and from_id = $1 and to_kind = 'issue' and to_id = 'ALPHA-1'`, closureMessage),
		`{"project_key":"ALPHA","target_project_keys":["ALPHA","BETA"]}`)"""),
])
edit("row_security_message_closure_test.go",[("""				`where suggested_kind = '` + kind + `' and suggested_id = '` + id + `'`, alpha, alpha, []any{index + 1, kind, id}},""","""				`where suggested_kind = '` + kind + `' and suggested_id = '` + id + `'`, alpha, widened, []any{index + 1, kind, id}},""")])
# The quoting message holds ALPHA beside its own project, so its link does too.
edit("row_keys_test.go",[
("""		"refs where from_kind = 'message'":      "BETA - - {GAMMA} false {}",""","""		"refs where from_kind = 'message'":      "BETA - - {ALPHA,GAMMA} false {}",""",2),
("""		"refs where from_kind = 'message'":      "GAMMA - - {GAMMA} false {}",""","""		"refs where from_kind = 'message'":      "GAMMA - - {ALPHA,GAMMA} false {}","""),
])
print("tests of the rule in")
