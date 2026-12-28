# the rule for second projects, on the tree given: registry, columns, tests
import sys,re
S=sys.argv[1]+"/internal/dispatch/store/"
def edit(p,pairs):
    s=open(S+p).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a[:110]); s=s.replace(a,b)
    open(S+p,"w").write(s)
c=open(S+"row_security_classes.go").read()
i=c.index("var RowSecurityClasses = RowSecurityList{\n"); assert c.endswith("\n}\n")
c=c[:i]+"var RowSecurityClasses = passSecondProjects(RowSecurityList{\n"+c[i+len("var RowSecurityClasses = RowSecurityList{\n"):-len("}\n")]+"})\n"
for name in ("ask_block_refs","block_refs","comment_block_refs","message_block_refs"):
    m=re.search(r'\t"'+name+r'":[^\n]*',c); line=m[0]
    assert "EachTarget" not in line and 'Targets: itemLinked("to_kind", "to_id"), Unkeyed' in line,line[:200]
    c=c.replace(line,line.replace('Targets: itemLinked("to_kind", "to_id"), Unkeyed','Targets: itemLinked("to_kind", "to_id"), EachTarget: true, Unkeyed'))
a='Targets: append(itemLinked("to_kind", "to_id"), copiedRowOf(secondProjectOf(rowOf("graph_nodes", `p.kind = t.from_kind and p.id = t.from_id`)))), EachTarget: true'
assert c.count(a)==1; c=c.replace(a,'Targets: itemLinked("to_kind", "to_id"), EachTarget: true')
open(S+"row_security_classes.go","w").write(c)
open(S+"row_security_second_projects.go","w").write('''package store

import "slices"

// homeAlone names, as "row parent", the rows that take a project from a row with second projects and leave those out, each
// with its reason.
var homeAlone = map[string]string{
	"project_access_changes events":      "its events change who has access, and copy nobody's words",
	"search_term_queue messages":         columnOwed,
	"user_threads messages":              columnOwed,
	"word_questions events":              columnOwed,
	"going_request_posts going_requests": "a run takes the second projects of its posts, and would give each post those of all the others; the policy of a post has to ask for the run",
}

const columnOwed = "the row has no column for them; the content surface adds it, or closes the row to requests"

// passSecondProjects gives each link that can hold several second projects those of every row that it takes a project from,
// so that a reader who may not read one end of a link may not read the link.
func passSecondProjects(classes RowSecurityList) RowSecurityList {
	for name, table := range classes {
		if table.Class == RowSecurityLink && table.EachTarget {
			table.Targets = slices.Concat(table.Targets, classes.missedSecondProjects(name))
			classes[name] = table
		}
	}
	return classes
}

// missedSecondProjects are the edges by which a row of name would take the second projects of its parents, and does not.
func (l RowSecurityList) missedSecondProjects(name string) []RowSecurityParent {
	var missed []RowSecurityParent
	for _, edge := range l[name].edges() {
		taken := func(other RowSecurityParent) bool { return other.Second && other.Table == edge.Table && other.On == edge.On }
		if edge.Second || !l[edge.Table].HasTargets() || homeAlone[name+" "+edge.Table] != "" ||
			slices.ContainsFunc(l[name].Targets, taken) || slices.ContainsFunc(missed, taken) {
			continue
		}
		edge.Second, edge.Required = true, ""
		missed = append(missed, edge)
	}
	return missed
}
''')
g=open(S+"row_security_graph.go").read()
for name in ("ask_block_refs","block_refs","comment_block_refs","message_block_refs"):
    a='{"'+name+'", []RowSecurityColumn{{"project_key", "text"}, {"owner", "text"}, {"parties", "text[]"}, {"target_project_key", "text"}}},'
    assert g.count(a)==1,name; g=g.replace(a,a.replace('{"target_project_key", "text"}','{"target_project_keys", "text[]"}'))
open(S+"row_security_graph.go","w").write(g)
open(S+"row_security_second_projects_test.go","w").write('''package store

import (
	"maps"
	"slices"
	"testing"
)

// secondsOfItsOwn names the tables whose second projects no edge of the registry gives, each with its reason.
var secondsOfItsOwn = map[string]string{
	"agent_sessions": "they are the projects that the session has written to, which its own writer keeps and its policy does not read",
}

// TestNoRowLeavesOutASecondProjectOfItsParents holds each table to the rule of passSecondProjects, and the rule's list of
// tables with second projects to the columns of the migrated database.
func TestNoRowLeavesOutASecondProjectOfItsParents(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	used := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(RowSecurityClasses)) {
		table := RowSecurityClasses[name]
		if !table.installed() || len(table.CustomKeyColumns) != 0 {
			continue
		}
		for _, edge := range table.edges() {
			if reason := homeAlone[name+" "+edge.Table]; reason != "" && !edge.Second {
				used[name+" "+edge.Table] = true
			}
		}
		for _, missed := range RowSecurityClasses.missedSecondProjects(name) {
			if RowSecurityClasses.gives(missed) {
				t.Errorf("%s takes the project of its row of %s where %s, and not that row's second projects", name, missed.Table, missed.On)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(homeAlone)) {
		if !used[name] {
			t.Errorf("homeAlone names %q, and no such row takes a project there", name)
		}
	}

	stored := map[string]bool{}
	for name, relation := range readCatalogRelations(t, database) {
		if !relation.View && relation.PartitionOf == "" && (slices.Contains(relation.Columns, "target_project_keys") || slices.Contains(relation.Columns, "target_project_key")) {
			stored[name] = true
		}
	}
	for _, name := range slices.Sorted(maps.Keys(stored)) {
		if table := RowSecurityClasses[name]; !table.HasTargets() && secondsOfItsOwn[name] == "" {
			t.Errorf("%s stores second projects, and the registry gives them to no row that takes a project from it", name)
		}
	}
}
''')
print("rule in")
