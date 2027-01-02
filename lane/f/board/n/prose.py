def sub(p,*prs):
    s=open(p).read()
    for a,b in prs:
        assert s.count(a)==1,(p,s.count(a),a[:90]); s=s.replace(a,b)
    open(p,'w').write(s)
D='docs/site/src/content/docs/dispatch/delivery.md'
sub(D,('''A Legion view is `{"kind":"legion","project":"<KEY>"}`, the project's Legion board, or
`{"kind":"legion_issue","issue":"<KEY>-<number>"}`, what Dispatch knows of Legion's work on one issue;
it may resume with''','''A Legion view is `{"kind":"legion_issue","issue":"<KEY>-<number>"}`, what Dispatch knows of Legion's
work on one issue; it may resume with'''),
('A page of an older build can still ask for `timeline`, `measures` or `pipeline`. It is answered\n','A page of an older build can still ask for `timeline`, `measures`, `pipeline` or `legion`. It is answered\n'),
('''- `error`, with the code `INVALID_FRAME`, `INVALID_PROJECT`, `PROJECT_NOT_FOUND`, `NOT_FOUND` or
  `LEGION_NOT_CONFIGURED`; and
''','''- `error`, with the code `INVALID_FRAME` or `NOT_FOUND`; and
'''),
('''  --view '{"kind":"legion","project":"<KEY>"}' --minutes 10 --compare
''','''  --view '{"kind":"legion_issue","issue":"<KEY>-<number>"}' --minutes 10
'''),
('''writes none. `--compare` takes a `legion` view alone. When the time is up, it reads the project's
Legion board (`GET /api/v1/projects/<KEY>/legion/board`) and writes whether it equals what the
probe holds, with the path of each value that differs in `differ`; it exits 1 when it does not, when no snapshot arrived to compare, or when a read
receives nothing for `--read-within <seconds>`, a time that starts over as each piece of the answer
arrives; without that flag a read has the page's own request deadline, `REQUEST_DEADLINE_MS` (30 s).
''','''writes none.
'''))
sub('packages/envoy/ARCHITECTURE.md',('share one live view of a Legion board or issue (`legion`, `legion_issue`; ',"share one live view of an issue's Legion state (`legion_issue`; "))
U='packages/envoy/.changes/unreleased/'
sub(U+'INFRA-10021-live-views-Changed-20270101-100000.yaml',
('the live views `legion` and `legion_issue` read their rows on the request pool.','the live view `legion_issue` reads its rows on the request pool.'),
('the row policies also decide what these views show: a title, a card or a wait that the policies hide is left out like one that does not exist. An issue keeps the priority that it takes from a hidden issue, and the board does not say whose it is. Each build of such a board reads the priorities with one more statement. While no project is private, a full member gets the same views with the same statements as before.',
 'the row policies also decide what this view shows: a wait or a read of the daemon that the policies hide is left out like one that does not exist. While no project is private, a full member gets the same view with the same statements as before.'))
sub(U+'INFRA-10021-delivery-counts-Changed-20261231-230000.yaml',('the live views `legion` and `legion_issue` give a reader','the live view `legion_issue` gives a reader'))
sub(U+'INFRA-4869-Added-20261123-234112.yaml',('''  every Legion view again: the `legion` board views and the `legion_issue` views. Postgres does not
  keep a notification sent while the listener was down, so before this change a board view could
  stay stale until the sampler's next read of its daemon.
''','''  every `legion_issue` view again. Postgres does not keep a notification sent while the listener
  was down.
'''))
sub(U+'pr2731-Added-20261104-004519.yaml',(", and the `/ws/live` socket gains a `legion` view that carries the board and pushes each change.",'.'))
sub('packages/contracts/.changes/unreleased/INFRA-7287-live-views-Removed-20261231-213000.yaml',('is a `legion` or a `legion_issue` view alone','is a `legion_issue` view alone'))
open(U+'INFRA-10462-live-legion-Removed-20270102-010500.yaml','w').write('''kind: Removed
body: |-
  The live socket `/ws/live` no longer serves the view `legion` of a project's Legion board.
  - A subscription to it is refused `UNKNOWN_VIEW`, as one to `timeline`, `measures` or `pipeline` is, and the socket stays open.
  - The view `legion_issue` of one issue stays. No page opened the board's view since the board's page went.
  - `GET /api/v1/projects/{key}/legion/board` and `GET /api/v2/projects/{key}/legion/board` still give the board.
  - The log line of a live view's recompute no longer has `compute_ms`, `read_cards_ms`, `read_priority_ms`, `read_telemetry_ms`, `read_wait_ms` and `read_other_ms`, which told how long the board's reads took.
time: 2027-01-02T01:05:00Z
custom:
  Issue: INFRA-10462
''')
open('packages/contracts/.changes/unreleased/INFRA-10462-live-legion-Removed-20270102-010500.yaml','w').write('''kind: Removed
body: |-
  `DeliveryLiveView` has no `legion` kind, and `DeliveryLiveBody` no `LegionBoardResponse`: the live socket no longer serves a project's Legion board. The kind `legion_issue` stays.
time: 2027-01-02T01:05:00Z
custom:
  Issue: INFRA-10462
''')
