import subprocess,sys,re
D='packages/envoy/internal/rolestore/'
W=D+'write_group.go'
F=[
('create does not look at the copy',W,'		if stored.Said != roles.GroupAbsent && stored.Said != roles.GroupUnread {','		if i == 0 && stored.Said != roles.GroupAbsent && stored.Said != roles.GroupUnread {'),
('create does not look at the first store',W,'		if stored.Said != roles.GroupAbsent && stored.Said != roles.GroupUnread {','		if i == 1 && stored.Said != roles.GroupAbsent && stored.Said != roles.GroupUnread {'),
('create goes on without an answer of the copy',W,'second.Said == roles.GroupUnread && !bus.BucketMissing(second.why)','second.Said == roles.GroupUnread && second.why == nil'),
('another side is taken',W,'	if change.Side != "" && change.Side != record.Side {','	if change.Side == roles.GroupMoving {'),
('a side is taken and forgotten',W,'	if change.Side != "" && change.Side != record.Side {\n		return roles.Group{}, fmt.Errorf("%s is on side %s, and only the program that moves a group gives it another one", s.key, record.Side)\n	}\n','	record.Side = cmp.Or(change.Side, record.Side)\n'),
('a list beside the other side is taken',W,'		if s.other.Side != record.Side || !record','		if !record'),
('a list beside a missing record is taken',W,'		if s.other.Side != record.Side || !record','		if s.other.Side != "" && s.other.Side != record.Side || !record'),
('a list during the own move is taken',W,'!record.StartedAt.IsZero() || !s.other','!s.other'),
('a list during the move of the other is taken',W,'!record.StartedAt.IsZero() || !s.other.StartedAt.IsZero() {','!record.StartedAt.IsZero() {'),
('an unchanged list is refused',W,'change.Roles != nil && !slices.Equal(change.Roles, record.Roles)','change.Roles != nil'),
('an empty list is no change',W,'change.Roles != nil && !slices.Equal(change.Roles, record.Roles)','len(change.Roles) > 0 && !slices.Equal(change.Roles, record.Roles)'),
('a whole record without a side',W,'	case change.Side == "":\n		missing = "its side"\n','	case change.Side == "":\n		record.Side = roles.GroupListener\n		return record, nil\n'),
('a whole record without its list',W,'	case s.key == bus.RoleGroupSmall && change.Roles == nil:\n','	case s.key == "" && change.Roles == nil:\n'),
('a whole record needs a list for the other group',W,'	case s.key == bus.RoleGroupSmall && change.Roles == nil:\n','	case change.Roles == nil:\n'),
('a whole record beside one of a move',W,'		if !stored.Group.StartedAt.IsZero() {','		if stored.Said == roles.GroupSpoiled && !stored.Group.StartedAt.IsZero() {'),
('a whole record beside a silent copy',W,'func (s groupState) anew(change GroupChange) (roles.Group, error) {\n	if err := s.secondIsSilent(); err != nil {\n		return roles.Group{}, err\n	}\n','func (s groupState) anew(change GroupChange) (roles.Group, error) {\n'),
('a whole record forgets the losses',W,'		record.LeasesLostAt = rolelease.Latest(record.LeasesLostAt, stored.Group.LeasesLostAt)\n','		record.LeasesLostAt = rolelease.Latest(record.LeasesLostAt, change.LeasesLostAt)\n'),
('a whole record that moves',W,'		return record, outsideAMove(s.key, record)\n','		return record, nil\n'),
('a record that moves is taken',W,'	if record.Side == roles.GroupMoving || !record.StartedAt.IsZero() {','	if !record.StartedAt.IsZero() && record.Side != roles.GroupMoving {'),
('a record with a start is taken',W,'	if record.Side == roles.GroupMoving || !record.StartedAt.IsZero() {','	if record.Side == roles.GroupMoving {'),
('the clocks are not compared',W,'	if !roleservice.ClockAgrees(read[0].at, before, after) {','	if before.IsZero() && !roleservice.ClockAgrees(read[0].at, before, after) {'),
('the number is the time alone',W,'max(record.Number, stored.Group.Number+1)','max(record.Number, min(stored.Group.Number, 1))'),
('the number does not start at the time',W,'	record.Number = uint64(w.now().Unix())\n','	record.Number = 1\n'),
('an unreadable copy is one that is away',W,' || errors.Is(stored.why, bus.ErrUnreadableSubject)',''),
('an unfit copy is one that is away',W,'(i == 0 || errors.Is(stored.why, errUnfit) || ','(i == 0 || '),
('a later release is overwritten',W,'		if away || stored.Said == roles.GroupNewer {','		if away {'),
('the look repairs',D+'bucket.go','|| b.looks {','{'),
('an answer alone is no record',D+'groups.go','	case record.Revision > 0:\n		stored.Said, stored.why = roles.GroupSpoiled, bus.ErrNoGoodValue\n',''),
('unwritten stops the write',W,'unfit: losesRecords','unfit: unfit'),
('the other writer is not told',W,'	if err == nil && !landed {','	if err == nil && !landed && store == 1 {'),
('the copy is not written',W,'written.CopyError = state.put(ctx, 1, text); written.CopyError != nil','written.CopyError = ctx.Err(); written.CopyError != nil'),
('no copy is a copy behind',W,'	case bus.BucketMissing(second.why):\n		written.Copy = CopyMissing\n',''),
('a copy that is behind counts as written',W,'			written.Copy = CopyBehind\n		}\n','			written.Copy = CopyWritten\n		}\n'),
]
T='^TestAGroupsRecordIsWrittenOutsideAMove$','./internal/rolestore/'
L=('^TestLastGoodGoesByTheListWhereTheStoreFailsToReadAValue$','./internal/bus/')
M=('^TestACopyThatTheStoreFailsToReadIsUnreadableAndNoOutage$','./internal/rolemailbox/jsstore/')
B='packages/envoy/internal/bus/kv_last_good.go'
C=('^TestTheCommand','./cmd/role-service/')
R=('^TestRecordsOfOthers$','./internal/rolestore/')
G='packages/envoy/cmd/role-service/change_group.go'
F=[f+(T,) for f in F]+[
('10051 of the newest value',B,'		if err != nil && !LeaderReturnedNoMessage(err) || isGood(now) {','		if err != nil && !errors.Is(err, nats.ErrMsgNotFound) || isGood(now) {',L),
('10051 of an older value',B,'			if LeaderReturnedNoMessage(err) {','			if errors.Is(err, nats.ErrMsgNotFound) {',L),
('the command does not wait',G,'	case <-time.After(roleservice.ActLimit):','	case <-time.After(time.Second):',C),
('a stop counts as the end of the wait',G,'		return 1\n	}\n	fmt.Fprintln(stdout, "The store can','	}\n	fmt.Fprintln(stdout, "The store can',C),
('a refused group does not count',G,'			failed = true\n','',C),
('one group alone is noted',G,'[]string{bus.RoleGroupSmall, bus.RoleGroupRest}','[]string{bus.RoleGroupSmall}',C),
('a loss of the leases is noted as another one',G,'asked.change.LeasesLostAt = now','asked.change.RestoredAt = now',C),
('a side without a group is taken',G,'given["side"] && !given["group"]','given["side"] && *group == ""',C),
('a list for both groups is taken',G,'given["roles"] && *group != "small"','given["roles"] && *group == "rest"',C),
('a bucket that drops records by age is taken',D+'open.go','	case config.MaxAge != 0 && !outcomes:\n','	case config.MaxAge < 0 && !outcomes:\n',R),
('a bucket that makes room is taken',D+'open.go','	case config.Discard != jetstream.DiscardNew:\n','	case config.Discard != jetstream.DiscardNew && config.MaxAge < 0:\n',R),
('10051 of a copy','packages/envoy/internal/rolemailbox/jsstore/jsstore.go','		if !bus.LeaderReturnedNoMessage(err) {','		if !refusedWith(err, nats.JSErrCodeMessageNotFound) {',M),
]
def run(what=T):
    p=subprocess.run(['go','test','-count=1','-timeout','300s','-v','-run',what[0],what[1]],cwd='packages/envoy',capture_output=True,text=True)
    o=p.stdout+p.stderr
    red=re.findall(r'--- FAIL: (.*?) \(',o)
    bad=[l for l in o.splitlines() if re.search(r'\.go:\d+:\d+: |^panic|\[build failed\]',l)]
    return p.returncode,red,bad,re.findall(r'--- PASS: (\S+) \(([\d.]+)s\)',o)
for what in T,L,M,C,R:
    code,red,bad,ok=run(what); print('PLAIN',code,red,bad[:3],[x for x in ok if x[0].count('/')<=1],flush=True)
for name,path,a,b,what in F:
    t=open(path).read()
    if t.count(a)!=1: print('NOT APPLIED',name,t.count(a),flush=True); continue
    open(path,'w').write(t.replace(a,b))
    code,red,bad,_=run(what); open(path,'w').write(t)
    leaves=[x for x in red if not any(y!=x and y.startswith(x+'/') for y in red)]
    print('BUILD ' if bad else 'RED ' if code else 'GREEN ',name,'|',len(leaves),leaves[:4],bad[:2],flush=True)
