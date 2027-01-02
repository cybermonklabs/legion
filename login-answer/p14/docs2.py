import difflib,subprocess
N='n/packages/envoy/internal/cipher/natscallout/'
def edit(p,*pairs):
    s=open(p).read()
    for a,b in pairs: assert s.count(a)==1,(p,s.count(a),a[:100]); s=s.replace(a,b)
    open(p,'w').write(s)
edit(N+'metrics.go',("past_bounds (the request's room held all that may wait or be refused in it, or as many as may wait for it waited to be opened), hub_gave_up","past_bounds (the request's room, or the line of those that wait to be opened, already held all it bounds), hub_gave_up"))
edit(N+'queue_test.go',('''		signature[0], signature[1] = signature[1], signature[0]
		if signature[0] == signature[1] {
			signature[0] ^= 1
		}
''','''		other := map[bool]byte{true: 'B', false: 'A'}
		signature[0] = other[signature[0] == 'A']
'''))
edit('n/packages/envoy/ARCHITECTURE.md',('''  A request is opened before it enters a room, since only then the auth service knows who asks, and as many are opened at once as the process has processors.
  Opening asks no database and no other program, and a step that does belongs behind the rooms.
''','''  A request is unsealed before it enters a room, since only then the auth service knows who asks.
  As many are unsealed at once as the process has processors, and 2,048 more may wait for that. The rest is dropped sealed.
  That wait counts against the time of the decision, so `deliver` takes the time of arrival and never blocks.
  What is read before the room has no checked signature, so it chooses the room and nothing else.
  The check comes in the room, once the request has its place, and the decision reads only what was checked.
  Unsealing asks no database and no other program, and a step that does belongs behind the rooms.
'''))
edit('n/docs/site/src/content/docs/broker/operate.md',
 ('because the replica already held 1024 requests of its kind waiting for a decision','because 1024 requests already waited for a decision in its room (one room is for `session` and `none`, the other for `service` and `clickhouse`)'),
 ('`past_bounds` (the replica already held 1024 requests of its kind waiting and 1024 being refused; sessions are one kind, and services with ClickHouse and the operator the other)','`past_bounds` (the request\'s room already held 1024 requests waiting and 1024 being refused, or 2048 requests of both rooms waited to be unsealed; one room is for sessions and connections without a credential, the other for services, ClickHouse and the operator)'))
edit('n/packages/envoy/infra/docs/nats-hub.md',('''**Memory.** At worst a copy holds 2,048 more waiting requests of 32 KiB each for the second set, so give
the pod 64 MiB more.
''','''**Memory.** At worst a copy holds 6,144 more waiting requests of 32 KiB each for the second set: 2,048 that
wait to be unsealed, and 2,048 in each of its two rooms. So give the pod 192 MiB more.
'''))
m=N+'testdata/mutants/'
def fault(name,file,a,b,head=None):
    p=m+name+'.patch'; src=open(N+file).read(); assert src.count(a)==1,(name,src.count(a)); new=src.replace(a,b); q='packages/envoy/internal/cipher/natscallout/'+file
    if head is None: x=open(p).read(); head=x[:x.index('--- a/')]
    open(p,'w').write(head+''.join(difflib.unified_diff(src.splitlines(True),new.splitlines(True),'a/'+q,'b/'+q)))
fault('nats-login-receipt-by-another-clock','queue.go','now: s.answer.deps.now()}','now: s.clock.Now()}')
fault('nats-session-path-request-without-a-time-as-1970','callout.go','''	if claims.IssuedAt > 0 {
		req.IssuedAt = time.Unix(claims.IssuedAt, 0)
	}
''','	req.IssuedAt = time.Unix(claims.IssuedAt, 0)\n')
fault('nats-login-one-room-for-both','queue.go','		return s.services\n','		return s.sessions\n','''# nats-login-one-room-for-both: services wait for their decisions in the room of the sessions, behind all that came before them.
# package: ./internal/cipher/natscallout/
# must fail: TestAFullRoomRefusesItsOwnAlone/sessions
# must fail: TestAFullRoomRefusesItsOwnAlone/services
''')
