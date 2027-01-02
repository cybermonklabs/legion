import re
A='packages/envoy/internal/dispatch/api/'
def one(t,a,b,n=1):
    assert t.count(a)==n,(a[:70],t.count(a)); return t.replace(a,b)
def turn(t):
    t=one(t,'''"/api/v1/issues/"+key+"/legion", nil, "alice")
		var answer struct {
			State struct {
				Roles []legion.RoleClaim `json:"roles"`
			} `json:"state"`
		}
''','''"/api/v2/issues/"+key+"?include=legion", nil, "alice")
		var answer struct {
			Legion struct {
				State struct {
					Roles []legion.RoleClaim `json:"roles"`
				} `json:"state"`
			} `json:"legion"`
		}
''')
    t=one(t,'"GET /api/v1/issues/%s/legion: status','"GET /api/v2/issues/%s?include=legion: status')
    return one(t,'answer.State.Roles; len(roles) != 1','answer.Legion.State.Roles; len(roles) != 1')
def grants(t):
    t=one(t,'''The reader is refused with a 404 that holds nothing of the issue: at v2 the
// code is the one of an issue that does not exist, and at v1 it is NOT_FOUND. The owner, who still reads the project, gets the phase and
// the failure of the daemon's read by the same request.
''','''The reader is refused as for an issue that does not exist, and the 404 holds
// nothing of the issue. The owner, who still reads the project, gets the phase and the failure of the daemon's read by the same request.
''')
    a=t.index('	for _, version := range []struct{ name, path'); b=t.index('			hook := &apitest.AfterTheViewerRead{}\n',a); c=t.index('		})\n	}\n}\n',b)
    body=''.join(l[2:] if l.startswith('\t\t\t') else l for l in t[b:c].splitlines(True))
    body=one(body,'"/api/" + version.name + "/issues/" + issue + version.path + version.query','"/api/v2/issues/" + issue + "?include=legion"')
    body=one(body,'''		what, code string
		response   *httptest.ResponseRecorder
''','''		what     string
		response *httptest.ResponseRecorder
''')
    body=one(body,'"the read that lost its project", version.lost, response','"the read that lost its project", response')
    body=one(body,'"a missing issue", "ISSUE_NOT_FOUND", asReader','"a missing issue", asReader')
    body=one(body,'answer.Code != refused.code {','answer.Code != "ISSUE_NOT_FOUND" {')
    body=one(body,'want 404 %s", refused.what, refused.response.Code, refused.response.Body, refused.code)','want 404 ISSUE_NOT_FOUND", refused.what, refused.response.Code, refused.response.Body)')
    return t[:a]+body+'}\n'+t[c+len('		})\n	}\n}\n'):]
EDIT={A+'tests/legion/legion_issue_daemon_test.go':turn,
 A+'tests/requests/snapshot_grants_legion_test.go':grants,
 A+'tests/legion/BUILD.bazel':lambda t: one(t,'        "//packages/envoy/internal/dispatch/legion/legiontest",\n',''),
 'packages/contracts/src/export-surface.main.json':lambda t: one(t,'    "DeliveryWindowView": "type",\n','')}
