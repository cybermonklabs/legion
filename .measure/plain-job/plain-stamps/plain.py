# The stamps' short way and the lock function that joins each pair once, on a packages/envoy tree: plain.py <packages/envoy>
import os,shutil,sys
here=os.path.dirname(os.path.abspath(__file__)); S=sys.argv[1]+"/internal/dispatch/store/"; F=sys.argv[1]+"/internal/dispatch/refs/"
new={}
def text(name): return new.get(name) or open(os.path.join(S,name)).read()
def edit(name,*pairs):
    s=text(name)
    for a,b in pairs:
        assert s.count(a)==1,(name,s.count(a),a[:120])
        s=s.replace(a,b)
    new[name]=s
s=text("row_security_lock_inputs.go")
i=s.index("func rowSecurityLockBody("); j=s.index("// rowSecurityLockReach is the condition")
new["row_security_lock_inputs.go"]=s[:i]+open(here+"/lock_body.go.txt").read()+s[j:]
edit("row_security_lock_inputs.go",
("	candidates []string\n	reaches    []string\n}\n","	candidates []string\n}\n"),
("// Each statement runs only where an input can name a row of its source, since one that finds no row still locks the\n// whole table. The guards read the inputs alone.\n",
 "// Each statement runs only where an input can name a row of its source, since one that finds no row still locks the\n// whole table. The guards read the inputs alone, all in one pass.\n"))
edit("row_security_stamp.go",
('	var renderedBody strings.Builder\n','	plain, err := cache.plainStampSQL()\n	if err != nil {\n		return "", err\n	}\n	var renderedBody strings.Builder\n'),
("set search_path = pg_catalog, public, pg_temp%s as $$\\ndeclare\\n  t public.%s%%rowtype;\\n  k record;\\n","set search_path = pg_catalog, public, pg_temp%s as $$\\ndeclare\\n  t public.%s%%rowtype;\\n%s  k record;\\n"),
("copy_pending boolean := false;\\n\", name, planCache, name)\n","copy_pending boolean := false;\\n\", name, planCache, name, opened)\n"),
("	var renderedBody strings.Builder\n","""	// The full way sets up some hundred variables, so it is a block of its own, which a row of the short way never enters.
	opened, closed := "", ""
	if plain != "" {
		opened, closed = "begin\\n"+plain+"declare\\n", ";\\nend"
	}
	var renderedBody strings.Builder
"""),
('	columns, err := columnsRead(rendered[strings.Index(rendered, "\\nbegin\\n"):], "t", "new", "old")\n','	columns, err := columnsRead(plain+rendered[fullWay:], "t", "new", "old")\n'),
('	renderedBody.WriteString("\\nbegin\\n")\n','	renderedBody.WriteString("\\nbegin\\n")\n	fullWay := renderedBody.Len()\n'),
('	body.WriteString("end\\n$$;\\n")\n','	body.WriteString("end" + closed + "\\n$$;\\n")\n'))
edit("row_security_classes.go",
("	// GenericPlanStamp sets plan_cache_mode = force_generic_plan on the stamp only where a measurement requires it.\n	GenericPlanStamp bool\n",
"""	// GenericPlanStamp sets plan_cache_mode = force_generic_plan on the stamp only where a measurement requires it. It also
	// gives the stamp of a link its short way (hasPlainStamp).
	GenericPlanStamp bool
	// PlainWhen is a condition on a row p of the table without which a stamp judges the row that names it the full way.
	PlainWhen string
"""),
('Owner: actorOwner("who"), Targets: itemLinked("to_kind", "to_id"), EachTarget: true, Unkeyed: true, KeyOrder: []string{"seq"}, LockOrder: 12000',
 'Owner: actorOwner("who"), Targets: relationLinked("to_kind", "to_id"), EachTarget: true, Unkeyed: true, KeyOrder: []string{"seq"}, LockOrder: 12000'),
("func itemNamedAfter(kind, id string, late lateItems) from {",
"""// relationLinked is itemLinked for a link that can hold a plain value in place of an end. No node has that kind.
func relationLinked(kind, id string) from {
	edges := itemLinked(kind, id)
	node := &edges[len(edges)-1]
	node.On = fmt.Sprintf("t.%s <> 'value' and ", kind) + node.On
	return edges
}

func itemNamedAfter(kind, id string, late lateItems) from {"""),
('	"graph_nodes":                    {Class: RowSecurityLink, ',"	\"graph_nodes\":                    {Class: RowSecurityLink, PlainWhen: `p.state <> 'gone' and p.visibility = 'project'`, "),
('\t"workflow_nodes":                 {Class: RowSecurityOwned, ', '\t"workflow_nodes":                 {Class: RowSecurityOwned, PlainWhen: `p.state <> \'gone\' and p.visibility = \'project\'`, '))
# A save calls the function with thousands of rows, seldom five times on one connection, and a plan for its own arrays copies
# them into every arm.
edit("graph_relationships_locks.go",("set search_path = pg_catalog, public, pg_temp\nas $graph_locks$","set search_path = pg_catalog, public, pg_temp\nset plan_cache_mode = force_generic_plan\nas $graph_locks$"))
edit(F+"BUILD.bazel",('        "outgoing_rows_test.go",\n','        "ordinary_save_stamps_test.go",\n        "outgoing_rows_test.go",\n'))
edit("row_security_lock_order_test.go",
('	"slices"\n','	"slices"\n	"strings"\n'),
("""		for _, found := range stampedSourceLock.FindAllStringSubmatch(body, -1) {
			locks[name] = append(locks[name], found[1])
		}
""","""		ways := map[string]string{name: body}
		if short, full, found := strings.Cut(body, "\\nend plain;\\n"); found {
			ways = map[string]string{name: full, name + " in its short way": short}
		}
		for way, text := range ways {
			for _, found := range stampedSourceLock.FindAllStringSubmatch(text, -1) {
				locks[way] = append(locks[way], found[1])
			}
		}
"""))
assert not os.path.exists(S+"row_security_stamp_plain.go")
for name,s in new.items(): open(os.path.join(S,name),"w").write(s)
for name in ("row_security_stamp_plain.go","row_security_stamp_plain_test.go"): shutil.copy(here+"/"+name,S)
shutil.copy(here+"/ordinary_save_stamps_test.go",F)
print("short way in")
