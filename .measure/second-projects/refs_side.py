# the refs side of the rule, on the refs directory given: no test of the message in the count, the fixture's list column, the raw test
import os,sys,shutil
R=sys.argv[1]+"/"
def edit(p,pairs):
    s=open(R+p).read()
    for a,b in pairs:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    open(R+p,"w").write(s)
s=open(R+"backlink_counts.go").read()
i=s.index("// refsSourceSeen is the test of a refs row's source"); j=s.index("// blockTupleArm is the same links as the block_refs arm")
s=s[:i]+s[j:]
assert s.count("}, refsSourceSeen())")==1; s=s.replace("}, refsSourceSeen())","}, unreservedEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen))")
assert s.count("Its source's test is\n// refsSourceSeen.\n")==1; s=s.replace("Its source's test is\n// refsSourceSeen.\n","Its source's test is\n// unreservedEnd's over the kinds a refs row's source can be (refsSources).\n")
assert s.count("(refsSourceSeen, over")==1; s=s.replace("(refsSourceSeen, over","(unreservedEnd, over")
assert "refsSourceSeen" not in s; open(R+"backlink_counts.go","w").write(s)
edit("issue_backlink_counts.go",[("		refsSourceSeen()\n","		unreservedEnd(refsSources, `r.from_kind`, `r.from_id`, false, backlinkSeen)\n")])
edit("backlink_comment_blocks_cost_test.go",[("kind, project_key, parties, target_project_key,","kind, project_key, parties, target_project_keys,"),
("values ($1::uuid, $2::text, $3::text, 'issue', $4::text, 'mentions', 'BSEEN', '{}', 'BSEEN', false,","values ($1::uuid, $2::text, $3::text, 'issue', $4::text, 'mentions', 'BSEEN', '{}', '{BSEEN}', false,")])
edit("visibility.go",[("A row that links two nodes holds\n// the projects of both, so a reader who has the row sees them,","A row that links two nodes holds\n// every project of both, so a reader who has the row sees them,")])
shutil.copy(os.path.join(os.path.dirname(os.path.realpath(__file__)),"link_ends_test.go"),R+"link_ends_test.go")
c=open(R+"visibility_census_test.go").read()
if '"ShortCardSourcesReadable"' not in c:
    edit("visibility_census_test.go",[('var writerSigned = []string{"PreventionRetractions"}','var writerSigned = []string{"PreventionRetractions", "ShortCardSourcesReadable"}'),
    ("""	"SourceText":       serverWork,
""","""	"SourceText":       serverWork,
	"ShortCardSourcesReadable": noNode + " - whether the caller's own run rests only on inputs that the caller may read, which its statement " +
		"tests with the row policies' own predicate on each input's table, so the registry's marker stands nowhere in it",
""")])
b=open(R+"BUILD.bazel").read()
a='        "linked_source_counts_test.go",\n'; assert b.count(a)==1
if '"link_ends_test.go"' not in b: open(R+"BUILD.bazel","w").write(b.replace(a,'        "link_ends_test.go",\n'+a))
print("refs side in")
