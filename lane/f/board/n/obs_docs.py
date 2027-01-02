import pathlib
W=pathlib.Path('/legion/scratch/tmp/i10462/c-obs')
def sub(p,pairs):
    p=W/p; s=p.read_text()
    for a,b in pairs:
        assert s.count(a)==1,(str(p),s.count(a),a[:90])
        s=s.replace(a,b)
    p.write_text(s)
d='docs/site/src/content/docs/dispatch/'
sub(d+'for-agents.md',[('`GET /api/v2/projects/{key}/legion/board`, `GET /api/v2/projects/{key}/legion/observations`, and `GET`, `PUT` and\n','`GET /api/v2/projects/{key}/legion/board`, and `GET`, `PUT` and\n')])
sub(d+'running-dispatch.md',[('`GET /api/v2/projects/{key}/legion/board`,\n`GET /api/v2/projects/{key}/legion/observations`, and `GET`, `PUT` and\n','`GET /api/v2/projects/{key}/legion/board`,\nand `GET`, `PUT` and\n')])
sub('docs/testing/a-test-in-dispatchs-smaller-packages-runs-beside-the-others.md',[(', and gives `TestLegionObservationsProcess` a stamped binary and the commit it is stamped with, so neither test runs a go command there.',', so the test runs no go command there.')])
c='packages/envoy/.changes/unreleased/'
sub(c+'INFRA-10471-time-years-Fixed-20270101-104100.yaml',[(''' where the answer repeats the time, and the whole
  list or an empty one elsewhere. `GET /api/v2/projects/{key}/legion/observations` keeps its answers:
  it reads its times by its own rules and repeats none.
''',''' where the answer repeats the time, and the whole
  list or an empty one elsewhere.
''')])
sub(c+'api-v1-first-ten-routes-go-Removed-20261231-033500.yaml',[('Nine keep their path','Eight keep their path'),('`GET /projects/{key}/privacy-state`, `GET /projects/{key}/legion/observations`, ','`GET /projects/{key}/privacy-state`, '),
 ('which answers a page.','which answers a page. In place of `GET /api/v1/projects/{key}/legion/observations`, call `GET /api/v2/issues/{key}/steps`, which answers the steps of one issue.')])
(W/c/'INFRA-10462-observations-Removed-20270101-193000.yaml').write_text('''kind: Removed
body: |-
  `GET /api/v2/projects/{key}/legion/observations`, the list of each change that Dispatch saw in the state of a project's Legion daemon, is gone.
  It answers `410 API_ROUTE_ENDED`, which names `GET /api/v2/issues/{key}/steps`: one issue's steps, each with its role, its start, its end and its result.
  Dispatch still records what it sees of a daemon.
time: 2027-01-01T19:30:00Z
custom:
  Issue: INFRA-10462
''')
(W/'packages/contracts/.changes/unreleased/INFRA-10462-observations-Removed-20270101-193000.yaml').write_text('''kind: Removed
body: |-
  The OpenAPI document of `/api/v2` no longer has `GET /api/v2/projects/{key}/legion/observations`, and its schemas `LegionObservationItem` and `PageOfLegionObservationItem` are gone.
time: 2027-01-01T19:30:00Z
custom:
  Issue: INFRA-10462
''')
