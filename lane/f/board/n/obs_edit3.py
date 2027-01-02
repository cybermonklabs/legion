import pathlib,re
W=pathlib.Path('/legion/scratch/tmp/i10462/c-obs')
E=W/'packages/envoy'
A=E/'internal/dispatch/api'
def sub(p,pairs):
    s=p.read_text()
    for a,b in pairs:
        assert s.count(a)==1,(str(p),s.count(a),a[:90])
        s=s.replace(a,b)
    p.write_text(s)
sub(E/'cmd/dispatch/BUILD.bazel',[('            "TestLegionObservationsProcess",\n',''),
 ('        "//packages/envoy/internal/dispatch/api/legion",\n',''),('        "//packages/envoy/internal/explaintest",\n',''),
 ('        "@com_github_santhosh_tekuri_jsonschema_v6//:jsonschema",\n','')])
sub(E/'cmd/dispatch/merge_bot_runtime_harness_test.go',[('\t"path/filepath"\n','\t"path/filepath"\n\t"regexp"\n'),
 ('func (r *runtimeRecorder) add(','var fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)\n\nfunc (r *runtimeRecorder) add(')])
sub(A/'tests/routes/BUILD.bazel',[('        "//packages/envoy/internal/dispatch/api/issues",\n','        "//packages/envoy/internal/dispatch/api/issues",\n        "//packages/envoy/internal/dispatch/api/issues/issuekit",\n')])
sub(A/'tests/access/sight_shown_at_test.go',[('\t"planted56held":                                 "GET /api/v2/projects/{key}/legion/observations",\n',''),
 ('var sightNeverShown = map[string]string{\n\t"planted46outsiderword": "the outsider alone reads the words they looked up; the seeds hold that they do while HIDDEN is public",\n',
  'var sightNeverShown = map[string]string{\n\t"planted46outsiderword": "the outsider alone reads the words they looked up; the seeds hold that they do while HIDDEN is public",\n\t"planted56held":         "the admission blocks leave out why a daemon holds an issue, and an issue\'s own read says it of a child that waits to start alone",\n')])
d=W/'docs/site/src/content/docs/dispatch'
two='''The observation-history route validates its own windows and paging.
Invalid windows or repeated window/filter keys return `400 INVALID_QUERY`; invalid or repeated paging values return `400 INVALID_LIMIT` or `400 INVALID_OFFSET`.
'''
for f in ('for-agents.md','running-dispatch.md'):
    sub(d/f,[(two,'')])
