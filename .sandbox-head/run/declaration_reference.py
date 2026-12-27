#!/usr/bin/env python3
import re

PACKAGE = '//packages/daemon/internal/runtime/sandbox'
LABELS = [PACKAGE + ':sandbox_test' + suffix for suffix in ('', '_shard_2', '_shard_3', '_shard_4')]
INNER = PACKAGE + ':sandbox_test_inner'
CHECKER = PACKAGE + ':memory_guard_kill_retry_check'
POSTGRES = PACKAGE + ':sandbox_postgres_test'
ARMS = {'E': LABELS}
MOVED = (
    'TestABuildWritesTheSlotOfAClaimWhoseRoleNamesNoAppAsOneNoClaimRunsIn',
    'TestAKeptPodTheStoreCannotRecordStartsNoRoleUntilItCan',
    'TestAKeptPodsStartRecordsThePodAndMarksTheNextPodOfItsVolume',
    'TestALaunchOfAClaimWhoseRoleNamesNoAppIntoAKeptPodIsRefusedBeforeAnyStart',
    'TestALaunchOfAClaimWhoseRoleNamesNoAppIsRefusedNamingTheRole',
    'TestChildIssueSuspensionKeepsItsParentRunning',
    'TestIssueSuspensionReadmissionResumesTheRetainedSession',
    'TestStoredPlanSlotCountDoesNotGrowRoleContainerMounts',
    'TestTheProductionPlanInventoryBuildsAndDriftsTheOtherRoleOfASharedKey',
)
PUBLIC_TAGS = {'E': ['block-network', 'cpu:4', 'go-case-cap', 'resources:memory:2100', 'x86_64']}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def absolute(value, owner):
    return owner.split(':')[0] + value if value.startswith(':') else value


def variable(value, owner):
    match = re.fullmatch(r'\$\((?:rootpath|rlocationpath|location) ([^ ()]+)\)', value)
    return absolute(match[1], owner) if match else None


def attrs(rule):
    attributes = rule.get('attribute', [])
    require(len({row['name'] for row in attributes}) == len(attributes), 'duplicate rule attribute')
    return {row['name']: row for row in attributes}


def validate_route(records, arm):
    rules = {}
    for record in records:
        if record.get('type') == 'RULE':
            rule = record['rule']
            require(rule['name'] not in rules, 'duplicate rule ' + rule['name'])
            rules[rule['name']] = rule
    split = arm == 'F'
    expected = {INNER, CHECKER} | set(ARMS[arm]) | ({POSTGRES + '_run', POSTGRES + '_service'} if split else {label + '_run' for label in LABELS})
    require(set(rules) == expected, 'missing or unexpected query label')

    def attribute(label, key):
        return attrs(rules[label]).get(key, {})

    def strings(label, key):
        return attribute(label, key).get('stringListValue', [])

    def scalar(label, key):
        return attribute(label, key).get('stringValue')

    def environment(label):
        return {entry['key']: entry['value'] for entry in attribute(label, 'env').get('stringDictValue', [])}

    require(rules[INNER]['ruleClass'] in ('go_test', 'go_test_binary'), 'inner is not a Go binary')
    require(not strings(INNER, 'args') and not strings(INNER, 'gotags'), 'inner adds arguments or build tags')
    require(scalar(INNER, 'race') in (None, 'auto', 'off'), 'sandbox race configuration changed')
    require(rules[CHECKER]['ruleClass'] == 'required_cases_check', 'required-case checker replaced')
    require(absolute(scalar(CHECKER, 'cases') or '', CHECKER) == PACKAGE + ':memory-guard-kill-retry.json', 'checker cases replaced')
    require(not strings(CHECKER, 'refuse_test_env'), 'checker environment contract changed')
    for index, label in enumerate(LABELS):
        require(rules[label]['ruleClass'] == ('sh_test' if split else 'service_test'), label + ': explicit deadline or wrapper changed')
        require(scalar(label, 'size') == 'small', label + ': size changed')
        timeout = attribute(label, 'timeout')
        require(timeout.get('stringValue') in (None, 'short'), label + ': timeout changed')
        require(not timeout.get('explicitlySpecified', False), label + ': explicit timeout added')
        require(sorted(strings(label, 'tags')) == PUBLIC_TAGS[arm], label + ': tags changed')
        require(attribute(label, 'deadline').get('explicitlySpecified', False) is False and scalar(label, 'deadline') is None, label + ': deadline added')
        require(strings(label, 'services') == ([] if split else ['//bazel/postgres:server']), label + ': private service changed')
        public_env = environment(label)
        require(public_env.get('LEGION_CASE_CAPS') == 'default' and public_env.get('LEGION_CASE_CAP_TARGET') == label and
                variable(public_env.get('LEGION_CASE_CAP_CHECK', ''), label) == '//bazel/casecap:check' and
                public_env.get('LEGION_GO_TARGET_ARG_COUNT') == ('3' if split else '1'), label + ': native case-cap binding changed')
        native = strings(label, 'args')
        require(native[7:] == (['-test.skip', '^(' + '|'.join(MOVED) + ')$$'] if split else []), label + ': test filter changed')
        require(len(native) >= 7 and native[:4] == ['--shard', str(index), '4', '--check'], label + ': shard/check arguments changed')
        require(variable(native[4], label) == CHECKER and variable(native[5], label) == INNER and native[6] == '-test.paniconexit0', label + ': checker/inner/filter changed')
        runner = label + '_run'
        if split:
            require(INNER in strings(label, 'data'), label + ': shared inner missing')
            continue
        require(absolute(scalar(label, 'test') or '', label) == runner, label + ': runner replaced')
        require(rules[runner]['ruleClass'] == 'sh_binary', runner + ': launcher rule changed')
        require(strings(runner, 'srcs') == ['//bazel/go:service-test-run.sh'], runner + ': launcher source changed')
        env = environment(runner)
        require(variable(env.get('SERVICE_TEST_INNER', ''), runner) == '//bazel/go:wrapper.sh', runner + ': Go wrapper bypassed')
        require(variable(env.get('SERVICE_TEST_TOOLS', ''), runner) == '//bazel/tools:with-tools.sh', runner + ': tools wrapper bypassed')
        for held in (label, runner, INNER):
            require(INNER in strings(held, 'data') or held == INNER, held + ': shared inner missing')
            shard = attribute(held, 'shard_count')
            count = shard.get('intValue', 0)
            require(count == 0 or (count == -1 and shard.get('explicitlySpecified') is False), held + ': extra Bazel sharding')
            require(attribute(held, 'flaky').get('booleanValue', False) is False, held + ': flaky enabled')
            require(not any(tag.startswith('deadline:') for tag in strings(held, 'tags')), held + ': deadline tag added')
            env = environment(held)
            for key in ('LEGION_DEADLINE_END', 'LEGION_DEADLINE_BUDGET', 'TESTBRIDGE_TEST_ONLY', 'TEST_TOTAL_SHARDS', 'TEST_SHARD_INDEX', 'GOMAXPROCS'):
                require(key not in env, held + ': unexpected deadline/filter/concurrency environment')
    if split:
        require(rules[POSTGRES]['ruleClass'] == 'timed_service_test', POSTGRES + ': wrapper changed')
        require(scalar(POSTGRES, 'size') == 'small' and scalar(POSTGRES, 'timeout') in (None, 'short'), POSTGRES + ': size or timeout changed')
        require(sorted(strings(POSTGRES, 'tags')) == ['block-network', 'cpu:4', 'deadline:60', 'go-case-cap', 'resources:memory:2100', 'x86_64'], POSTGRES + ': tags changed')
        native = strings(POSTGRES, 'args')
        require(len(native) == 6 and native[0] == '60' and variable(native[1], POSTGRES) == POSTGRES + '_service' and variable(native[2], POSTGRES) == INNER and
                native[3:] == ['-test.paniconexit0', '-test.run', '^(' + '|'.join(MOVED) + ')$$'], POSTGRES + ': arguments changed')
        require(strings(POSTGRES + '_service', 'services') == ['//bazel/postgres:server'] and
                absolute(scalar(POSTGRES + '_service', 'test') or '', POSTGRES) == POSTGRES + '_run', POSTGRES + ': service changed')
        cap = environment(POSTGRES + '_service')
        require(cap.get('LEGION_CASE_CAPS') == 'default' and cap.get('LEGION_CASE_CAP_TARGET') == POSTGRES, POSTGRES + ': native case-cap binding changed')
    return {'arm': arm, 'public_tags': PUBLIC_TAGS[arm], 'labels': ARMS[arm], 'public_size': 'small', 'public_timeout_seconds': 60,
            'shards': 4, 'moved': list(MOVED) if split else [],
            'source_pinned_contract': {'parallelism': 8, 'testwait_margin_seconds': 30},
            'checker': CHECKER}
