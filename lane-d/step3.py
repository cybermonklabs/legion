import sys
R='/legion/scratch/tmp/door/'
D='packages/daemon/internal/daemon/'; C='packages/daemon/internal/dispatch/'
W=len(sys.argv)>1 and sys.argv[1]=='write'
def sub(p,prs):
    s=open(R+p,encoding='utf-8').read()
    for a,b,n in prs:
        if s.count(a)!=n: print('BAD',p,a[:90],s.count(a),n); continue
        s=s.replace(a,b)
    if W: open(R+p,'w',encoding='utf-8').write(s)
V='/api/v2/issues/'; N='/api/internal/issues/'
sub(C+'notice.go',[('"/api/v2/issues/"+url.PathEscape(key)+"/notice-comments"','internalIssuePath(key)+"/notices"',1),('	"net/url"\n','',1)])
sub(C+'client.go',[('"%s/attestations/%d/%s/%s/%d", workflowIssuePath(issue)','"%s/attestations/%d/%s/%s/%d", internalIssuePath(issue)',1)])
sub(C+'client_test.go',[('"PUT /api/v2/issues/OTHER-7/attestations/','"PUT /api/internal/issues/OTHER-7/attestations/',1)])
sub(C+'api_calls_test.go',[('"POST /api/v2/issues/{key}/notice-comments"','"POST /api/internal/issues/{key}/notices"',1),('"PUT /api/v2/issues/{key}/attestations/','"PUT /api/internal/issues/{key}/attestations/',1)])
sub(C+'missing_route_test.go',[('		"the role holders": func','''		"a notice": func(ctx context.Context, c *HTTPClient) error {
			return c.PostNoticeComment(ctx, issue, "The workspace was kept.", "key", nil)
		},
		"a verdict": func(ctx context.Context, c *HTTPClient) error {
			return c.PutAttestation(ctx, issue, AttestationKey{Generation: 1, Task: "a", Attester: "b"}, report.AttestationWrite{})
		},
		"the role holders": func''',1)])
sub(D+'attestation_record_publish_test.go',[(V+'LEGION-208/attestations/',N+'LEGION-208/attestations/',1)])
sub(D+'dispatch_board_test.go',[('path == "'+V+'"+key+"/notice-comments"','path == "'+N+'"+key+"/notices"',1),('strings.HasPrefix(path, "'+V+'"+key+"/attestations/")','strings.HasPrefix(path, "'+N+'"+key+"/attestations/")',1)])
sub(D+'message_key_scratch_dispatch_test.go',[('"'+V+'" + issue + "/notice-comments"','"'+N+'" + issue + "/notices"',1),('"POST '+V+'" + issue + "/notice-comments"','"POST '+N+'" + issue + "/notices"',1),
 ('	if route == "notice-comments" {\n		version = "/api/v2"','	if route == "notices" {\n		version = "/api/internal"',1),('"/notice-comments"','"/notices"',3)])
sub(D+'message_key_test.go',[(V+'LEGION-1/notice-comments',N+'LEGION-1/notices',1)])
sub(D+'notice_retention_test.go',[('"/api/v2/issues/" + run.issue + "/notice-comments"','"/api/internal/issues/" + run.issue + "/notices"',1),
 ('run.fixture.scratch.base+"'+V+'"+run.issue+"/notice-comments"','run.fixture.scratch.base+"'+N+'"+run.issue+"/notices"',1),
 ('strings.HasSuffix(request.URL.Path, "/notice-comments")','strings.HasSuffix(request.URL.Path, "/notices")',1)])
sub(D+'outbox_scratch_dispatch_test.go',[('postAs(t, d, issue, "notice-comments"','postAs(t, d, issue, "notices"',1),('" '+V+'" + issue + "/notice-comments"','" '+N+'" + issue + "/notices"',1)])
sub(D+'role_holders_real_sessions_live_test.go',[('"'+V+'"+r.bulk[1]+"/notice-comments"','"'+N+'"+r.bulk[1]+"/notices"',1)])
P='packages/envoy/internal/dispatch/api/platform/'
sub(P+'route_api_v1_writes_~test_slow+post.go',[('"refuse_notice is accepted only for POST /api/v2/issues/<key>/notice-comments and makes its keyed run','"refuse_notice is accepted only for POST /api/internal/issues/<key>/notices or POST /api/v2/issues/<key>/notice-comments, and makes its keyed run',1)])
sub(P+'slow_write_hook.go',[('''	if input.RefuseNotice {
		key, ownPrefix := strings.CutPrefix(input.Path, "/api/v2/issues/")
		key, notice := strings.CutSuffix(key, "/notice-comments")
		if input.Method != http.MethodPost || !ownPrefix || !notice || key == "" || strings.Contains(key, "/") {
			core.WriteError(w, r, apicode.InvalidBody, "refuse_notice takes only POST /api/v2/issues/<key>/notice-comments")
			return
		}
	}
''','''	if input.RefuseNotice && (input.Method != http.MethodPost || !noticePath(input.Path)) {
		core.WriteError(w, r, apicode.InvalidBody,
			"refuse_notice takes only POST /api/internal/issues/<key>/notices or POST /api/v2/issues/<key>/notice-comments")
		return
	}
''',1),('func (s *Server) SlowedByTestHook(','''func noticePath(path string) bool {
	for prefix, suffix := range map[string]string{"/api/internal/issues/": "/notices", "/api/v2/issues/": "/notice-comments"} {
		rest, under := strings.CutPrefix(path, prefix)
		key, notice := strings.CutSuffix(rest, suffix)
		if under && notice && key != "" && !strings.Contains(key, "/") {
			return true
		}
	}
	return false
}

func (s *Server) SlowedByTestHook(''',1)])
for name in ('%2Fapi%2Fv1%2Fwrites%2F_test%2Fslow.json','%2Fapi%2Fv2%2F_test%2Fwrites%2Fslow.json'):
    for lt,gt in (('<','>'),('\\u003c','\\u003e')):
        t=open(R+'packages/contracts/schemas/dispatch-openapi-test-hooks/paths/'+name).read()
        a='refuse_notice is accepted only for POST /api/v2/issues/'+lt+'key'+gt+'/notice-comments and makes'
        if a in t: sub('packages/contracts/schemas/dispatch-openapi-test-hooks/paths/'+name,[(a,'refuse_notice is accepted only for POST /api/internal/issues/'+lt+'key'+gt+'/notices or POST /api/v2/issues/'+lt+'key'+gt+'/notice-comments, and makes',1)]); break
    else: print('BAD',name)
if W:
    open(R+'packages/daemon/.changes/unreleased/INFRA-10463-daemon-notices-verdicts-Changed-20270102-050000.yaml','w').write('''kind: Changed
body: |-
  The daemon sends its notices on an issue and the verdicts of its tasks to Dispatch under `/api/internal`.
  It needs a Dispatch that has #21580.
  At an older Dispatch it keeps each notice and each verdict and sends it again until Dispatch serves the call.
time: 2027-01-02T05:00:00Z
custom:
  Issue: INFRA-10463
''')
