#!/usr/bin/env python3
from collections import defaultdict
import json
from pathlib import Path
import sys

root = Path('/work/.tmp/infra9347-multiprocess.M0R8lsJi')
rotation = 'TestAStagedKeyRotationAcrossThreeAppliesKeepsPeopleSignedIn'
fleet = 'TestTwoProcessesAnnounceTheirBuildOnce'
refusal = 'TestAProcessWhoseKeySetALivePeerDoesNotShareRefusesToStart'
page = 'TestAPageUpdateOutsideTheSchemaHasNoEffectOnEitherProcess'
schema = 'TestTwoProcessesNeverAdmitAStaleSchemaWrite'
migrate = 'TestMigrateAppliesEveryEmbeddedMigrationAndEveryPassThenExitsZero'
foreign = 'TestADecisionsRecordOfAnotherBuildReleasesNoWait'
clean = {rotation, fleet, refusal, page, schema, migrate,
         'TestTheOutboxPublishesEachEventOnceAcrossBothProcesses',
         'TestTwoProcessesKeepPlansWritableWhenOneLearnsTaskPullRequests'}
page_modes = {
    '3a-restart-before-the-predecessor', '3b-predecessor-from-the-other-process',
    '3c-predecessor-from-the-same-page', '5-mixed-frame',
    '5-mixed-frame-sender-disconnected-before-the-predecessor',
    '5-mixed-frame-restart-between-the-park-and-the-predecessor',
}
schema_stages = {'notify_held', 'listener_reconnect', 'process_restart'}


def records(stem):
    acts, output = {}, defaultdict(str)
    for line in (root / (stem + '.jsonl')).read_text().splitlines():
        row = json.loads(line)
        name, act = row.get('Test', ''), row['Action']
        if act in ('pass', 'fail', 'skip'):
            if name in acts:
                raise ValueError(f'{stem}: duplicate terminal action {name}')
            acts[name] = act
        if 'Output' in row:
            output[name] += row['Output']
    if acts.get('') not in ('pass', 'fail'):
        raise ValueError(f'{stem}: no completed package verdict')
    return acts, output


def ensure(condition, why):
    if not condition:
        raise ValueError(why)


def top(acts):
    return {name for name in acts if name and '/' not in name}


def verify():
    acts, _ = records('round2-final')
    ensure(top(acts) == clean and set(acts.values()) == {'pass'}, 'wrong clean population or verdict')
    ensure({name.partition('/')[2] for name in acts if name.startswith(page+'/') and name.count('/')==1}
           == page_modes | {'own-apply'}, 'missing or added page mode')
    ensure(sum(name.startswith(page+'/own-apply/') for name in acts) == 11, 'missing or extra direct row')
    print('Eight top-level passes; all six independent parked modes and 11 direct page rows')
    acts, _ = records('round2-schema-green')
    ensure(top(acts) == {schema} and set(acts.values()) == {'pass'} and
           all(acts.get(schema+'/'+name) == 'pass' for name in schema_stages), 'final stale stages did not pass')
    acts, _ = records('round2-foreign-release')
    ensure(top(acts) == {foreign} and set(acts.values()) == {'pass'}, 'cross-build guard did not pass')
    print('All three stale stages and the two-build release guard passed on final source')
    acts, log = records('round2-control-workflow')
    signatures = {rotation:'after the refresh that followed the promote does not open',
                  fleet:'the stream holds 2 server.started envelopes, want 1',
                  refusal:'logged that it serves'}
    ensure(top(acts) == set(signatures) and all(acts.get(n)=='fail' and s in log[n]
                                               for n,s in signatures.items()), 'wrong workflow fault outcomes')
    acts, log = records('round2-control-page-stamped')
    ensure(all(acts.get(page+'/'+n)=='fail' and 'DOC_SCHEMA' in log[page+'/'+n] for n in page_modes),
           'wrong parked page fault verdict')
    name = page+'/own-apply/1-list-in-a-requirement'
    ensure(acts.get(name)=='fail' and 'want SyncStatus 0 and the refusal' in log[name] and
           sum(n.startswith(page+'/own-apply/bound-') and a=='pass' for n,a in acts.items())==3,
           'direct page fault or adjacent clean controls did not trigger')
    for stem, stage in [('round2-control-schema-stamped','notify_held'),
                        ('round2-control-schema-reconnect','listener_reconnect'),
                        ('round2-control-schema-restart','process_restart')]:
        acts, log = records(stem)
        name = schema+'/'+stage
        ensure(acts.get(name)=='fail' and all(text in log[name] for text in (
            'accepted incompatible task metadata from obsolete editor',
            'the obsolete editor changed the live room')), f'{stem}: did not fail both assertions')
    print('All five functional controls failed as predicted, including all parked modes and each stale stage')
    acts, log = records('control-wrong-release')
    ensure(top(acts)=={migrate} and acts[migrate]=='fail' and
           '[migrate]: exit 0, want 0 and output containing' in log[migrate], 'wrong release identity fault outcome')
    print('Unstamped mismatch control: release command exited 0; expected build identity assertion failed')


if __name__ == '__main__':
    try:
        verify()
    except (ValueError, OSError, KeyError, TypeError) as error:
        print(f'UNKNOWN or FAIL: {error}', file=sys.stderr)
        sys.exit(1)
