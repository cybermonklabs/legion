import argparse
import ast
import collections
import dataclasses
import datetime
import hashlib
import io
import itertools
import json
import os
import re
import sys
import tokenize

MS = 1_000_000
HOUR = 3_600_000 * MS
CI_LIMIT = 35 * 24 * HOUR
OPEN = 2 ** 62
DATA_DIR = os.path.dirname(os.path.realpath(__file__))
ACTIVITY_SERVER = os.path.dirname(os.path.dirname(DATA_DIR))
IMPORTS = {'argparse', 'ast', 'collections', 'dataclasses', 'datetime', 'hashlib', 'io',
           'itertools', 'json', 'os', 're', 'sys', 'tokenize'}
AUDIT = collections.Counter()


def deny_unsafe(event, args):
    if event.startswith(('subprocess.', 'os.exec', 'os.posix_spawn')) or event in {
        'os.system', 'os.fork', 'os.forkpty', 'pty.spawn',
    }:
        AUDIT['subprocess'] += 1
        raise PermissionError('oracle cannot start a process')
    if event.startswith('socket.'):
        raise PermissionError('oracle cannot access the network')
    if event == 'open' and isinstance(args[0], (str, bytes)):
        path = os.path.realpath(os.fsdecode(args[0]))
        if path.startswith(ACTIVITY_SERVER + os.sep) and not path.startswith(DATA_DIR + os.sep):
            AUDIT['reader'] += 1
            raise PermissionError('oracle cannot open Activity implementation files')


sys.addaudithook(deny_unsafe)

GROUPS = ('work', 'waiting', 'stalled', 'interrupted', 'outside_classifier', 'residual_gap', 'unknown')
WAITS = ('refused_model_call', 'failed_model_request', 'build_wait', 'merge_queue_wait', 'ci_wait',
         'person_wait', 'agent_wait', 'command_wait', 'idle', 'interrupted_other', 'cause_unknown')
MEMBERS = ('model_work', 'tool_work', 'stalled', 'residual_gap', 'unknown', *WAITS)
PARTS = tuple(sorted(set(GROUPS) | set(WAITS) | {'model_work', 'failed_request_in_model'}))
WAIT_GROUPS = {'waiting', 'interrupted', 'outside_classifier'}
PR_PARTS = ('merge_queue_wait', 'ci_wait', 'agent_wait')
MODEL_PARTS = ('model_work', 'failed_model_request')
COMMAND_PARTS = ('build_wait', 'command_wait')
RULES = {str(i) for i in range(1, 15)} | {'fact', 'L1', 'L1-unknown', 'gap', 'residual', 'conflict'}
INPUTS = {'span', 'set', 'facts', 'messages', 'edges', 'lastMessage', 'callClasses', 'jobs',
          'envoyCalls', 'declaredWaits', 'pullRequests', 'ciRuns', 'legion', 'admission',
          'lostIntervals', 'asks', 'toolCalls', 'intervals', 'toolHours'}
DEFECTS = {'unread', 'absent', 'corrupt', 'conflict', 'outcome_unknown', 'unrecognized'}
OLD = 'r6-2026-12-22.2'
NEW = 'r6-2026-12-28.1'
SUBSCRIBE = 'envoy_subscribe'
UNSUBSCRIBE = 'envoy_unsubscribe'
DECLARE = 'declare_wait'
DIRECT = {SUBSCRIBE, UNSUBSCRIBE, DECLARE}
NAMES = re.compile(r'\b(?:envoy_(?:subscribe|unsubscribe|send|list|publish|unpublish|inbox|sessions|whoami|role_get|role_set)|declare_wait)\b')
CLOCK = re.compile(r'(\d{4}-\d\d-\d\d)[Tt ](\d\d:\d\d:\d\d)(?:\.(\d{1,9}))?([Zz]|[+-]\d\d:\d\d)\Z')
SHORT_NAMESPACES = frozenset('agent dispatch envoy ghostwispr github legion role slack team whatsapp'.split())
MAX_SUBJECT_BYTES = 4032
EPOCH = datetime.datetime(1970, 1, 1)
PHASE_OF_ROLE = {
    'planner': 'planning',
    'implementer': 'implementing',
    'tester': 'testing',
    'reviewer': 'reviewing',
    'merger': 'merging',
}
PARENT_INPUT_ROLES = {'user', 'user:agent', 'custom:irc:incoming'}


def exact(instant):
    match = CLOCK.fullmatch(instant)
    if match is None:
        raise ValueError('invalid RFC 3339 nanosecond instant')
    day, time, fractional, zone = match.groups()
    delta = datetime.datetime.fromisoformat(day + 'T' + time) - EPOCH
    seconds = delta.days * 86_400 + delta.seconds
    if zone not in ('Z', 'z'):
        hours, minutes = int(zone[1:3]), int(zone[4:6])
        if hours >= 24 or minutes >= 60:
            raise ValueError('invalid RFC 3339 offset')
        seconds += (hours * 3600 + minutes * 60) * (1 if zone[0] == '-' else -1)
    value = seconds * 1000 * MS + int((fractional or '').ljust(9, '0'))
    if not -OPEN < value < OPEN:
        raise ValueError('instant is outside the supported range')
    return value


@dataclasses.dataclass(frozen=True)
class Domain:
    pattern: re.Pattern
    minimum: int
    bounds: tuple[int, int] | None = None

    def accepts(self, token):
        return self.pattern.fullmatch(token) is not None and (
            self.bounds is None or self.bounds[0] <= int(token) <= self.bounds[1]
        )


SEGMENT = Domain(re.compile(r'[^. \t\r\n*>]+'), 1)
GROUP_JID_FIRST = Domain(re.compile(r'[^. \t\r\n*>]+@g'), 3)
DIGITS = Domain(re.compile(r'[0-9]+'), 1)
INT32 = Domain(re.compile(r'[1-9][0-9]{0,9}'), 1, (1, 2**31 - 1))
SIGNED_INT64 = Domain(re.compile(r'0|-?[1-9][0-9]{0,18}'), 1, (-2**63, 2**63 - 1))
STREAM_NUMBER = Domain(re.compile(r'[1-9][0-9]{0,8}'), 1)
PROJECT_KEY = Domain(re.compile(r'[A-Z][A-Z0-9]{1,9}'), 2)
ISSUE_KEY = Domain(re.compile(r'[A-Z][A-Z0-9]*-[0-9]+'), 3)
ARTIFACT_SLUG = Domain(re.compile(r'[a-z0-9]+(?:-[a-z0-9]+)*'), 1)
ROLE_TOKEN = Domain(re.compile(r'[a-z0-9][a-z0-9_-]*'), 1)
ENVOY_PROJECT = Domain(re.compile(r'(?:_|[A-Z][A-Z0-9]{1,9})'), 1)
DOMAINS = {
    'segment': SEGMENT,
    'sanitized_segment': SEGMENT,
    'whatsappGroup': GROUP_JID_FIRST,
    'digits': DIGITS,
    'int32': INT32,
    'signedInt64': SIGNED_INT64,
    'streamNumber': STREAM_NUMBER,
    'projectKey': PROJECT_KEY,
    'issueKey': ISSUE_KEY,
    'artifactSlug': ARTIFACT_SLUG,
    'roleToken': ROLE_TOKEN,
    'envoyProject': ENVOY_PROJECT,
    'nativeSessionID': Domain(re.compile(r'[-/_=A-Za-z0-9]{1,1905}'), 1),
    'canonicalMinute': Domain(re.compile(r'[1-9][0-9]{0,2}'), 1, (1, 180)),
}


@dataclasses.dataclass(frozen=True)
class SubjectPattern:
    prefix: tuple
    suffix: tuple = ()
    open_run: int | None = None
    since: int | None = None
    requires_event_token: bool = False

    def matches(self, tokens):
        wildcard = tokens[-1] == '>'
        fixed_count = len(tokens) - wildcard
        if self.requires_event_token and fixed_count <= len(self.prefix):
            return False
        arity = len(self.prefix) + len(self.suffix)
        if self.open_run is None:
            if len(tokens) > arity or (not wildcard and arity != fixed_count):
                return False
            slots = self.prefix + self.suffix
        else:
            run = max(self.open_run, len(tokens) - arity)
            if not wildcard and arity + run != fixed_count:
                return False
            slots = self.prefix + (SEGMENT,) * run + self.suffix
        length = len(slots) - 1
        for token, slot in zip(itertools.chain(tokens[:fixed_count], itertools.repeat('*')), slots):
            if isinstance(slot, Domain):
                if token == '*':
                    length += slot.minimum
                elif slot.accepts(token):
                    length += wire_bytes(token)
                else:
                    return False
            elif token in ('*', slot):
                length += wire_bytes(slot)
            else:
                return False
        return length <= MAX_SUBJECT_BYTES


@dataclasses.dataclass(frozen=True)
class Publisher:
    key: str
    origin: str
    anchors: tuple
    grammar: tuple
    traffic: tuple
    kind: str
    number: int | None
    exception_wrapper: bool
    family_claim: tuple[str, ...] = ()
    wrapped_by: str | None = None

    def wrap(self, prefix, key):
        def wrap_patterns(patterns):
            return tuple(dataclasses.replace(pattern, prefix=prefix + pattern.prefix) for pattern in patterns)

        return dataclasses.replace(self, anchors=wrap_patterns(self.anchors), grammar=wrap_patterns(self.grammar),
                                   traffic=wrap_patterns(self.traffic), kind='other', number=None,
                                   family_claim=(), wrapped_by=key)


def slot_options(slot):
    if slot['t'] == 'lit':
        return ((slot['v'],),)
    domain = slot['domain']
    if domain == 'closed_set':
        return tuple((value,) for value in slot['members'])
    if domain == 'rolePath':
        return ((ROLE_TOKEN,), (ENVOY_PROJECT, ROLE_TOKEN))
    return ((DOMAINS[domain],),)


def fixed_patterns(options):
    return (tuple(itertools.chain.from_iterable(parts)) for parts in itertools.product(*options))


def compile_publisher(row):
    slots = row['slots']
    options = [slot_options(slot) for slot in slots]
    anchor = tuple(SEGMENT if slot.get('waived_by_anchor') else choices[0][0]
                   for slot, choices in zip(slots, options))
    tail = row.get('tail')
    since = exact(row['since']) if 'since' in row else None
    event_allow = row.get('event_allow')
    supplemental = row.get('event_supplemental', {})
    if tail is not None:
        domain = tail['domain']
        if domain in ('dispatch_event_vocabulary', 'closed_set'):
            events = (*event_allow, *supplemental) if domain == 'dispatch_event_vocabulary' else tail['members']
            tails = tuple(tuple(event.split('.')) for event in events)
        elif domain == 'rolePath':
            tails = slot_options(tail)
        elif domain == 'segment':
            tails = ((),)
        elif domain == 'sanitized_segment':
            tails = ((),)
            ci_options = []
            for (leaf,) in options[-1]:
                if leaf in tail['finite_for']:
                    ci_options.extend((leaf, action) for action in tail['finite_for'][leaf])
                elif leaf in tail['open_for']:
                    ci_options.append((leaf, SEGMENT))
                else:
                    ci_options.append((leaf,))
            options[-1] = ci_options
        else:
            raise ValueError(f"unknown publisher tail domain {domain!r}")
    else:
        tails = ((),)

    open_tail = tail['min_tokens'] if tail and tail['domain'] == 'segment' else None
    grammar, traffic = [], []
    lengths = set()
    for fixed, suffix in itertools.product(fixed_patterns(options), tails):
        pattern = SubjectPattern(fixed + suffix, open_run=open_tail, since=since)
        lengths.add(len(pattern.prefix))
        grammar.append(pattern)
        if row['credit']:
            if event_allow is None or (event := '.'.join(suffix)) in event_allow:
                traffic.append(pattern)
            elif event in supplemental:
                traffic.append(dataclasses.replace(pattern, since=exact(supplemental[event])))

    variable = next((i for i, slot in enumerate(slots) if slot.get('variable_run')), None)
    if variable is not None:
        anchors = (SubjectPattern(anchor[:variable], anchor[variable + 1:], slots[variable]['min_tokens']),)
    elif tail and tail['domain'] == 'rolePath':
        anchors = (SubjectPattern(anchor, open_run=tail['min_tokens']),)
    else:
        anchors = tuple(SubjectPattern(anchor + (SEGMENT,) * (length - len(anchor)), open_run=open_tail)
                        for length in sorted(lengths))
    event_slot = tail or slots[-1]
    if (row['key'].startswith('notifications.dispatch.')
            and event_slot.get('domain') in ('dispatch_event_vocabulary', 'closed_set')):
        anchors += tuple(SubjectPattern(prefix, open_run=1, requires_event_token=True)
                         for prefix in fixed_patterns(options[:event_slot['index']]))
    pr = row.get('pr')
    number = next((slot['index'] for slot in slots if slot.get('name') == 'number'), None) if pr == 'numbered' else None
    kind = 'pull_request' if pr else 'dispatch' if row['dispatch_issue'] else 'other'
    return Publisher(row['key'], row['origin'], anchors, tuple(grammar), tuple(traffic), kind, number,
                     exception_wrapper=row.get('exception_wrapper', True),
                     family_claim=tuple(row.get('family_claim', ())))


def compile_publishers(facts):
    rows = facts['rows']
    direct = tuple(compile_publisher(row) for row in rows if row['matcher'] and not row['wrapper'])
    wrapped = tuple(body.wrap(tuple(slot['v'] for slot in marker['slots']), marker['key'])
                    for marker in rows if marker['wrapper']
                    for body in direct if body.grammar and body.exception_wrapper)
    return direct + wrapped


def envoy_publisher_coverage():
    """Return the signed family projections represented by compiled matching patterns."""
    return {
        'schema': 1,
        'family_keys': sorted({row.key for row in PUBLISHERS if row.grammar and row.origin == 'local'}
                              | {row.wrapped_by for row in PUBLISHERS if row.wrapped_by is not None}),
        'retained_family_keys': sorted({row.key for row in PUBLISHERS if row.grammar and row.origin == 'retained-external'}),
        'grammar_family_keys': sorted({row.key for row in PUBLISHERS if row.grammar and row.origin == 'grammar-domain'}),
        'crediting_family_keys': sorted({row.key for row in PUBLISHERS if row.traffic}),
    }


def source_ns(value):
    if type(value) is not int or not -OPEN < value * MS < OPEN:
        raise ValueError('invalid millisecond source bound')
    return value * MS


def bound(value):
    return OPEN if value is None else source_ns(value)


def ms_text(ns):
    ms, fraction = divmod(abs(ns), MS)
    text = f'{ms}.{fraction:06d}'.rstrip('0').rstrip('.') if fraction else str(ms)
    return '-' + text if ns < 0 else text


def intersect(a, b):
    lo, hi = max(a[0], b[0]), min(a[1], b[1])
    return (lo, hi) if lo < hi else None


def inside(span, x):
    return span[0] <= x < span[1]


def row_span(row, first='from_ms', last='to_ms'):
    return source_ns(row[first]), bound(row[last])


def pair_span(pair):
    return source_ns(pair[0]), bound(pair[1])


def gap(input_name, key, defect, members):
    return Decision('cause_unknown', 'gap', ((input_name, str(key), defect),), tuple(sorted(set(members))))


def utf16(text):
    return text.encode('utf-16-be', 'surrogatepass')


def source_order(source):
    return tuple(utf16(field if field is not None else '') for field in source)


def ordered_sources(sources):
    return tuple(sorted(set(sources), key=source_order))


def unknown_time_order(key):
    member, group, sources = key
    return member, group, tuple(source_order(source) for source in sources)


@dataclasses.dataclass(frozen=True)
class Decision:
    member: str
    rule: str
    sources: tuple = ()
    unknown: tuple = ()
    unknown_groups: tuple = ()
    subscription: int | None = dataclasses.field(default=None, compare=False)


@dataclasses.dataclass(frozen=True)
class Slice:
    lo: int
    hi: int
    group: str
    decision: Decision
    notes: tuple = ()
    classes: tuple = ()

    def wire(self):
        d = self.decision
        return [str(self.lo), str(self.hi), d.member, self.group, d.rule, list(map(list, d.sources)),
                list(d.unknown), list(d.unknown_groups), list(map(list, self.notes)), list(self.classes)]


def unresolved(decision):
    return decision.unknown if decision.rule == 'gap' else (decision.member,)


def combine_gaps(gaps):
    return Decision('cause_unknown', 'gap', ordered_sources(s for g in gaps for s in g.sources),
                    tuple(sorted({part for g in gaps for part in g.unknown})))


def strongest(decisions):
    ranked = PR_PARTS
    known, uncertain = [], []
    for decision in decisions:
        if decision is not None:
            (uncertain if decision.rule == 'gap' else known).append(decision)
    cause = min(known, key=lambda item: ranked.index(item.member), default=None)
    winners = [g for g in uncertain if cause is None or any(ranked.index(p) < ranked.index(cause.member) for p in g.unknown)]
    return combine_gaps(winners) if winners else cause


def alternative(source, a, b):
    if a is None and b is None:
        return None
    if a is not None and b is not None and a.rule != 'gap' and b.rule != 'gap' and a.member == b.member:
        return a
    options = [option for option in (a, b) if option is not None]
    return Decision('cause_unknown', 'gap', ordered_sources([source, *(s for option in options for s in option.sources)]),
                    tuple(sorted({p for option in options for p in unresolved(option)})))


def refused(data):
    return isinstance(data, dict) and 'refused' in data


def read_gap(data, name, members):
    return gap(name, 'read', 'unread', members) if refused(data) else None


def spans_in(value):
    return [pair_span(pair) for pair in value]


def json_args(text):
    try:
        parsed = json.loads(text)
        return parsed if isinstance(parsed, dict) else None
    except (TypeError, ValueError):
        return None


def topic_key(topic):
    return 'notifications.' + topic if topic.partition('.')[0] in SHORT_NAMESPACES else topic


def wire_bytes(value):
    return len(value.encode('utf-8', errors='surrogatepass'))


def wire_tokens(topic):
    wire = topic_key(topic)
    tokens = wire.split('.')
    if (not all(tokens) or '>' in tokens[:-1] or wire_bytes(wire) > MAX_SUBJECT_BYTES
            or any(char in wire for char in ' \t\r\n')):
        return None
    return tokens


def topic_list(value):
    return isinstance(value, list) and all(isinstance(topic, str) for topic in value)


def raw_call(row, disposition, legacy):
    tool, at, error, text, cut = row['newest']
    ident = row['call_id']
    if at is None:
        return None
    at = source_ns(at)
    args = json_args(text)
    if disposition is None and tool in ('eval', 'write'):
        if tool == 'eval' and cut and args is None or tool == 'write' and cut and (args is None or not isinstance(args.get('path'), str)):
            return (at, ident, 'cut', tool, None, None)
        return None
    if disposition is not None:
        if 'no_call' in disposition:
            return None
        if 'cut' in disposition:
            return (at, ident, 'cut', tool, None, None)
        if 'unparsed' in disposition:
            op = DECLARE if 'declare_wait' in text and not re.search(r'envoy_(?:subscribe|unsubscribe)', text) else 'wildcard'
            return (at, ident, op, None, 'corrupt', None)
        op, topics = disposition['op'], disposition['topics']
        if tool == 'write':
            args = json_args(args.get('content')) if args else None
    elif tool == 'legion' and args and args.get('op') == DECLARE:
        op, topics = DECLARE, []
    elif tool in DIRECT:
        op = tool
        topics = args.get('topics') if args is not None else None
        if error is True:
            return None
        if (args is None or ('topics' in args and not topic_list(topics))
                or (op == SUBSCRIBE and topics is None)):
            return (at, ident, DECLARE if op == DECLARE else 'wildcard', None, 'corrupt', None)
    else:
        return None
    if error is True and tool != 'eval':
        return None
    defect = None if error is False and not legacy else 'outcome_unknown'
    if op == DECLARE:
        try:
            wake = exact(args['wake_at'])
            wait = args['waiting_on']
            if not isinstance(wait, str):
                raise ValueError('waiting_on is not text')
        except (KeyError, TypeError, ValueError):
            return (at, ident, DECLARE, None, 'corrupt', None)
        return (at, ident, DECLARE, wait, defect, wake)
    return (at, ident, op, None if topics is None else tuple(topics), defect, None)


def failed_mark(row):
    if row['row_role'] != 'assistant' or row['row_kind'] != 'error':
        return False
    text = row['body'].strip(' ')
    first, _, rest = text.partition('\n')
    if not first.startswith('stopReason:'):
        return False
    stop = first.removeprefix('stopReason:').strip().lower()
    body = re.sub(r'^Retry budget exhausted after \d+ retries: ', '', rest.strip(' '), flags=re.I)
    if stop == 'aborted' or stop.startswith('refusal'):
        return False
    if re.search(r'refusal|cyber_policy|invalid_prompt|content was flagged|flagged as potentially violating', body, re.I):
        return False
    if re.fullmatch(r'misalignment_policy_violation: .*|Provider finish_reason: content_filter|invalid_request_error: Request blocked\.', body, re.I | re.S):
        return False
    if re.search(r'no request goes to|The apiKey command .* produced no key', body, re.I | re.S):
        return False
    return not (stop == 'stop_sequence' and re.search(r'credit', body, re.I))


def exit_mark(row):
    role,kind,text = row['row_role'],row['row_kind'],row['body']
    if role == 'assistant' and kind == 'error':
        return 'Previous OMP process exited before completing the turn' in text and not failed_mark(row)
    if role == 'user' and kind == 'user':
        return text.startswith('Your previous process ended because')
    return role in {'custom:legion-relaunch', 'custom:legion_relaunch'}


def pr_topic(tokens, repository, matches):
    assigned = repository.split('/')
    if assigned != tokens[2:4] or any('_' in token or token == '*' for token in assigned):
        return 'absent'
    numbers = set()
    for match in matches:
        if match.number is None or match.number >= len(tokens):
            return 'absent'
        token = tokens[match.number]
        if not re.fullmatch(r'[1-9][0-9]{0,15}', token) or int(token) >= 2**53:
            return 'absent'
        numbers.add(int(token))
    return next(iter(numbers)) if len(numbers) == 1 else 'absent'


def envoy_filter(topic, repository, at=None, *, packed=False):
    tokens = wire_tokens(topic)
    if tokens is None:
        return 'corrupt'
    if any(tuple(tokens[:len(row.family_claim)]) == row.family_claim
           and not any(shape.matches(tokens) for shape in row.grammar)
           for row in PUBLISHER_CLAIMS):
        return 'corrupt'
    credited = [row for row in PUBLISHERS if any(
        (shape.since is None or at is not None and at >= shape.since) and shape.matches(tokens)
        for shape in row.traffic)]
    if credited:
        kinds = {row.kind for row in credited}
        if kinds == {'pull_request'}:
            return pr_topic(tokens, repository, credited)
        return 'dispatch' if kinds == {'dispatch'} else 'other'
    if any(shape.matches(tokens) for row in PUBLISHERS for shape in row.grammar):
        return None
    if packed or any(shape.matches(tokens) for row in PUBLISHERS for shape in row.anchors):
        return 'corrupt'
    return None


def selector_key(call_id, raw):
    key = json.dumps([call_id, raw], ensure_ascii=False, separators=(',', ':'))
    return key.encode('utf-8', errors='backslashreplace').decode('utf-8')


def selector_source(path, call_id, raw, defect='unrecognized'):
    return path, selector_key(call_id, raw), defect


def pull_request_key(number):
    return f'pull request {number}'


def wait_prs(text, repository):
    explicit = r'\b(?:PR|pull request)\s*#?'
    markers = rf'{re.escape(repository)}#|{explicit}' if repository else explicit
    return {int(number) for number in re.findall(rf'(?:{markers})([0-9]+)', text, re.I | re.ASCII)}


def typed_change(state, at, role):
    phase, phase_at, claims, corrupt = None, -OPEN, {}, []
    for row in state:
        t = source_ns(row['at_ms'])
        if t > at:
            break
        data = json_args(row['event'])
        changes = data.get('changes') if data else None
        if not isinstance(changes, list):
            corrupt.append((t, row['seq']))
            continue
        for change in changes:
            if not isinstance(change, dict):
                corrupt.append((t, row['seq']))
                continue
            kind = change.get('kind', change.get('type', change.get('field')))
            if kind == 'claim':
                if isinstance(change.get('new'), str) and isinstance(change.get('role'), str):
                    claims[change['role']] = (change['new'], t)
                else:
                    corrupt.append((t, row['seq']))
            elif kind == 'phase':
                if isinstance(change.get('new'), str):
                    phase, phase_at = change['new'], t
                else:
                    corrupt.append((t, row['seq']))
    claim, claim_at = claims.get(role, (None, -OPEN))
    return phase, claim, claims, [row for row in sorted(set(corrupt)) if not row[0] < min(phase_at, claim_at)], sorted(set(corrupt))


@dataclasses.dataclass(frozen=True)
class Subscription:
    at: int
    call_id: str
    raw: str
    eligibility: int | str | None
    sources: tuple = ()

    def credit_order(self):
        return -self.at, utf16(self.call_id), utf16(self.raw)


class Session:
    def __init__(self, data):
        self.data = data
        self.window = tuple(map(int, data['window_ns']))
        self.role = data.get('role')
        self.issue = data.get('issue')
        self.kind = data['kind']
        self.worker = self.kind == 'worker'
        self.subagent = self.kind == 'subagent'
        self.repository = data.get('repository', '')
        self.span_row = data.get('span')
        self.interval_row = data.get('intervals')
        self.version = self.interval_row.get('classifier_version') if self.interval_row else None
        self.marks_read = data.get('marks', [])
        self.calls_read = data.get('calls', [])
        self.tools_read = data.get('toolCalls', [])
        self.ci_read = data.get('ciRuns', [])
        self.pr_read = data.get('pullRequestSpans', [])
        self.events_read = data.get('workerEvents', [])
        self.states_read = data.get('stateChanges', [])
        self.admission_read = data.get('admission', [])
        self.lost_read = data.get('lostIntervals', [])
        self.edges_read = data.get('edges', [])
        self.last_read = data.get('last')
        self.jobs_read = data.get('jobs', [])
        self.classes_read = data.get('callClasses', [])
        self.classes_asked = data.get('classes_asked')
        self.ask_read = data.get('askOpenings', [])
        self.closes_read = data.get('askCloses', [])
        self.legacy_calls = data.get('legacy_calls', False)
        self.captured_now = data.get('captured_now', self.window[1])
        self.repository_rows()
        disposition = data.get('dispositions', {})
        call_rows = self.rows(self.calls_read)
        self.call_starts = {row['call_id']: source_ns(row['newest'][1]) for row in call_rows
                            if row['newest'][1] is not None}
        self.topic_results = {}
        self.undated_direct_targets = 0
        self.calls = sorted(
            call for row in call_rows
            if (call := raw_call(row, disposition.get(row['call_id']), self.legacy_calls))
        )
        self.marks = collections.defaultdict(list)
        for row in self.rows(self.marks_read):
            self.marks[source_ns(row['at_ms'])].append(row)
        self.refusals = [row_span(row) for row in self.rows(self.lost_read) if 'refusal' in row['causes']]
        self.tool_spans = [(row_span(row), row['class'], row['call_id']) for row in self.rows(self.tools_read)]
        self.events = sorted(self.rows(self.events_read), key=lambda row: row['at_ms'])
        self.states = sorted(self.rows(self.states_read), key=lambda row: (row['at_ms'], row['seq']))
        covered = data.get('admission_covered_from', -OPEN)
        self.admission = sorted(
            (row for row in self.rows(self.admission_read) if row.get('prior') or source_ns(row['at_ms']) >= covered),
            key=lambda row: (row['at_ms'], row['seq']),
        )
        self.jobs = sorted(self.rows(self.jobs_read), key=lambda row: row['at_ms'])
        self.classes = {row['call_id']: row['call_class'] for row in self.rows(self.classes_read)}
        self.openings = self.rows(self.ask_read)
        self.closes = collections.defaultdict(set)
        for row in self.rows(self.closes_read):
            self.closes[row['ask_id']].add(row_span(row))

    @staticmethod
    def rows(value):
        return value if isinstance(value, list) else []

    def repository_rows(self):
        self.prs = {}
        for row in self.rows(self.pr_read):
            pr = row['pr']
            try:
                queue = spans_in(row.get('queue', []))
                active = [*queue, *spans_in(row.get('active', []))]
                if any(b <= a for a, b in active):
                    raise ValueError('invalid active bounds')
                merges = sorted({source_ns(t) for t in row.get('merged_ats', [])})
                occurrences = sorted({source_ns(t) for t in row.get('close_occurred_ats', [])})
                receipts = {source_ns(t) for t in row.get('close_received_ats', [])}
                witnesses = row.get('close_witnesses', [])
                if len(occurrences) == len(receipts) == 1:
                    witnesses = [*witnesses, [occurrences[0] // MS, next(iter(receipts)) // MS]]
                for event, delivery in witnesses:
                    occurrence, receipt = source_ns(event), source_ns(delivery)
                    if occurrence > receipt:
                        raise ValueError('invalid close witness')
                    receipts.discard(receipt)
                conflict = len(merges) > 1 or bool(merges and any(b > merges[0] for _, b in active))
                bad = (merges[0], 'conflict') if conflict else None
                invalid_at = row.get('invalid_merge_received_ats', [])
                if invalid_at:
                    malformed = min(source_ns(t) for t in invalid_at)
                    if bad is None or malformed < bad[0]:
                        bad = (malformed, 'corrupt')
                self.prs[pr] = (queue, active, merges[0] if merges and not bad else None, occurrences, sorted(receipts), bad)
            except (TypeError, ValueError, KeyError):
                self.prs[pr] = ([], [], None, [], [], (-OPEN, 'corrupt'))
        self.attempts = collections.defaultdict(list)
        for row in self.rows(self.ci_read):
            a, b = row_span(row)
            key = f"{row['run_id']} attempt {row['run_attempt']}"
            self.attempts[row['pull_request']].append((a, b, key))

    def pull_request(self, pr, x, rule):
        refusal = read_gap(self.pr_read, 'pullRequests', PR_PARTS)
        if refusal:
            return refusal
        source_key = pull_request_key(pr)
        missing = gap('pullRequests', source_key, 'absent', PR_PARTS)
        record = self.prs.get(pr)
        if record is None:
            return missing
        queues, active, merged, _, _, bad = record
        if bad and x >= bad[0]:
            return gap('pullRequests', source_key, bad[1], PR_PARTS)
        if merged is not None and x >= merged:
            return None
        if any(inside(queue, x) for queue in queues):
            return Decision('merge_queue_wait', rule)
        if not any(inside(span, x) for span in active):
            return missing
        ci_parts = ('ci_wait', 'agent_wait')
        refusal = read_gap(self.ci_read, 'ciRuns', ci_parts)
        if refusal:
            return refusal
        for a, b, key in self.attempts[pr]:
            if a <= x and b < a:
                return gap('ciRuns', key, 'corrupt', ci_parts)
            if a <= x < min(b, a + CI_LIMIT):
                return Decision('ci_wait', rule)
        return gap('ciRuns', source_key, 'absent', ci_parts)

    def filter_topic(self, topic, at, *, packed=False):
        key = topic, at, packed
        if key not in self.topic_results:
            self.topic_results[key] = envoy_filter(topic, self.repository, at, packed=packed)
        return self.topic_results[key]

    def envoy_target_filters(self, targets):
        for kind, field, call_id in targets:
            if kind != 'envoy':
                continue
            at = self.call_starts.get(call_id)
            selectors = field.split(' ')
            packed = len(selectors) > 1
            filters = [(raw, self.filter_topic(raw, at, packed=packed), call_id) for raw in selectors]
            if any(eligibility == 'corrupt' for _, eligibility, _ in filters):
                yield field, 'corrupt', call_id
            else:
                yield from filters

    def topic(self, raw, call_id, eligibility, x, rule):
        path = 'intervals' if rule == '6' else 'envoyCalls'
        if isinstance(eligibility, int):
            cause = self.pull_request(eligibility, x, rule)
        elif eligibility in ('dispatch', 'other'):
            cause = Decision('agent_wait', rule)
        else:
            return gap(path, raw, eligibility, PR_PARTS)
        if cause is not None and cause.rule != 'gap':
            return dataclasses.replace(cause, sources=(selector_source(path, call_id, raw, None),))
        return cause

    def subscription(self, x, unmatched):
        refusal = read_gap(self.calls_read, 'envoyCalls', PR_PARTS)
        if refusal:
            return refusal
        states, wildcard, renewals = {}, [], {}
        for at, key, op, value, defect, wake in self.calls:
            if at > x:
                break
            source = ('envoyCalls', key, defect)
            if op == 'wildcard':
                wildcard.append(source)
                for topic, attempts in states.items():
                    states[topic] = [dataclasses.replace(row, sources=ordered_sources([*row.sources, source]))
                                     for row in attempts]
            elif op == SUBSCRIBE:
                for raw in value:
                    topic = topic_key(raw)
                    eligibility = self.filter_topic(raw, at)
                    attempts = states.get(topic, [])
                    attempt = Subscription(at, key, raw, eligibility, (source,) if defect else ())
                    earlier = attempts[-1] if attempts else None
                    if defect is None:
                        if (earlier and earlier.at == at and not earlier.sources
                                and eligibility not in (None, 'corrupt', 'absent')):
                            attempt = min(earlier, attempt, key=Subscription.credit_order)
                        states[topic] = [attempt]
                    elif earlier is None or (earlier.eligibility is None and eligibility is not None):
                        states[topic] = [attempt]
                    else:
                        if eligibility in self.prs and any(
                                earlier.at < closed <= at for closed in self.prs[eligibility][3]):
                            attempts.append(attempt)
                        elif earlier.sources:
                            attempts[-1] = dataclasses.replace(
                                earlier, sources=ordered_sources([*earlier.sources, source]))
            elif op == UNSUBSCRIBE:
                affected = tuple(states) if value is None else tuple(map(topic_key, value))
                if defect is None:
                    for topic in affected:
                        states.pop(topic, None)
                    if value is None:
                        wildcard.clear()
                else:
                    for topic in affected:
                        if topic in states:
                            states[topic] = [
                                dataclasses.replace(row, sources=ordered_sources([*row.sources, source]))
                                for row in states[topic]
                            ]
            elif op == DECLARE and defect is None:
                for pr in wait_prs(value, self.repository):
                    renewals[pr] = at
        attempts = sorted(itertools.chain.from_iterable(states.values()), key=Subscription.credit_order)
        for row in attempts:
            pr = row.eligibility
            if isinstance(pr, int) and not row.sources:
                renewals[pr] = max(row.at, renewals.get(pr, row.at))
        decisions = [Decision('cause_unknown', 'gap', ordered_sources(wildcard), tuple(sorted(PR_PARTS)))] if wildcard else []
        for row in attempts:
            renewed, sources = row.at, row.sources
            if row.eligibility is None:
                unmatched.append(selector_source('envoyCalls', row.call_id, row.raw))
                continue
            pr = row.eligibility if isinstance(row.eligibility, int) else None
            cause = self.topic(row.raw, row.call_id, row.eligibility, x, '7')
            if cause is None:
                continue
            if pr in self.prs:
                renewed = max(renewed, renewals.get(pr, renewed))
                _, _, _, occurrences, receipts, _ = self.prs[pr]
                if any(renewed < at <= x for at in occurrences):
                    continue
                if any(at > renewed for at in receipts):
                    sources = ordered_sources([*sources, ('pullRequests', pull_request_key(pr), 'absent')])
            if sources:
                defects = (item for item in cause.sources if item[2] is not None)
                decisions.append(Decision('cause_unknown', 'gap', ordered_sources([*sources, *defects]),
                                          tuple(sorted(unresolved(cause)))))
            else:
                decisions.append(dataclasses.replace(cause, subscription=renewed))
        winner = strongest(decisions)
        if winner is None or winner.rule == 'gap':
            return winner
        renewal = max(decision.subscription for decision in decisions
                      if decision.member == winner.member and decision.subscription is not None)
        return dataclasses.replace(winner, subscription=renewal)

    def declared(self, x):
        refusal = read_gap(self.calls_read, 'declaredWaits', PR_PARTS)
        if refusal:
            return refusal
        decision = None
        for at, key, op, text, defect, wake in self.calls:
            if at > x:
                break
            if op != DECLARE:
                continue
            if wake is not None and x >= wake:
                if defect is None:
                    decision = None
                continue
            if text is None:
                value = gap('declaredWaits', key, 'corrupt', PR_PARTS)
            else:
                prs = wait_prs(text, self.repository)
                value = strongest(self.pull_request(pr, x, '8') for pr in prs) if prs else Decision('agent_wait', '8')
            decision = value if defect is None else alternative(('declaredWaits', key, defect), value, decision)
        return decision

    def command(self, target, call_id, start):
        if self.version == NEW:
            return Decision('command_wait', '6')
        if re.fullmatch(r'bg_\d+', target):
            failure = read_gap(self.jobs_read, 'jobs', COMMAND_PARTS)
            if failure:
                return failure
            from_ns = self.data.get('jobs_covered_from', -OPEN)
            launches = [row for row in self.jobs if from_ns <= source_ns(row['at_ms']) <= start]
            if from_ns > source_ns(self.span_row['span_from']):
                return gap('jobs', target, 'absent', COMMAND_PARTS)
            corrupt = next((row for row in launches if not row['job']), None)
            matching = [row for row in launches if row['job'] == target]
            if corrupt:
                return gap('jobs', corrupt['launch_call'], 'corrupt', COMMAND_PARTS)
            if not matching:
                return gap('jobs', target, 'absent', COMMAND_PARTS)
            call_id = matching[-1]['launch_call']
        failure = read_gap(self.classes_read, 'callClasses', COMMAND_PARTS)
        if failure:
            return failure
        if self.classes_asked is not None and call_id not in self.classes_asked:
            return gap('callClasses', call_id, 'unread', COMMAND_PARTS)
        if call_id not in self.classes:
            return gap('callClasses', call_id, 'absent', COMMAND_PARTS)
        return Decision('build_wait' if self.classes[call_id] == 'lean build' else 'command_wait', '6')

    def targets(self, wait, targets, a, b, x, unmatched):
        direct = {'build':'build_wait', 'sleep':'command_wait', 'lock':'command_wait',
                  'ci':'ci_wait', 'merge_queue':'merge_queue_wait', 'person':'person_wait',
                  'subagent':'agent_wait', 'reply':'agent_wait'}
        kinds = list(dict.fromkeys(kind for kind, _, _ in targets))
        if kinds:
            wait = kinds[(x - a) * len(kinds) // (b - a)]
        if wait in direct:
            return Decision(direct[wait], '6')
        if wait == 'command':
            matching = [(target, call_id) for kind, target, call_id in targets if kind == wait]
            if not matching:
                return gap('callClasses', '', 'absent', COMMAND_PARTS) if self.version == OLD else Decision('command_wait', '6')
            decisions = [self.command(target, call_id, a) for target, call_id in matching]
            if any(d.member == 'build_wait' for d in decisions):
                return Decision('build_wait', '6')
            gaps = [d for d in decisions if d.rule == 'gap']
            return combine_gaps(gaps) if gaps else decisions[0]
        if wait == 'envoy':
            decisions = []
            for raw, eligibility, call_id in self.envoy_target_filters(targets):
                if eligibility is None:
                    unmatched.append(selector_source('intervals', call_id, raw))
                else:
                    decisions.append(self.topic(raw, call_id, eligibility, x, '6'))
            return strongest(decisions)
        return None

    def legion(self, x, outside):
        if not self.worker:
            return None
        failure = read_gap(self.events_read, 'legion', ('idle','agent_wait'))
        if failure:
            return failure
        before = [event for event in self.events if source_ns(event['at_ms']) <= x]
        ended = bool(before and before[-1]['event_kind'] == 'end')
        launch_scope = before if ended else self.events
        if not any(event['event_kind'] == 'launch' for event in launch_scope):
            return gap('legion', 'launch', 'absent', ('idle','agent_wait'))
        if ended:
            return Decision('idle', '9')
        failure = read_gap(self.states_read, 'legion', ('idle','agent_wait'))
        if failure:
            return failure
        if not self.states:
            return gap('legion', self.issue or 'issue', 'absent', ('idle','agent_wait'))
        phase, claim, claims, idle_corrupt, claim_corrupt = typed_change(self.states, x, self.role)
        if self.role == 'architect':
            if claim_corrupt:
                return self.legion_corrupt(claim_corrupt, ('agent_wait',))
            if claim == 'idle' and any(role != self.role and state == 'working' for role, (state, _) in claims.items()):
                return Decision('agent_wait', '11')
        else:
            if idle_corrupt:
                return self.legion_corrupt(idle_corrupt, ('idle',))
            if claim == 'idle' and phase is not None and phase != PHASE_OF_ROLE.get(self.role):
                return Decision('idle', '10')
        failure = read_gap(self.admission_read, 'admission', ('agent_wait',))
        if failure:
            return failure
        snapshot = next((row for row in reversed(self.admission) if source_ns(row['at_ms']) <= x), None)
        if snapshot is None:
            if 'admission' in self.data or not self.data.get('synthetic'):
                return gap('admission', 'admission', 'absent', ('agent_wait',))
            return None
        if self.issue in snapshot['waiting']:
            return Decision('agent_wait', '11')
        return None

    @staticmethod
    def legion_corrupt(events, members):
        return combine_gaps([gap('legion', f'Legion state event at {ms_text(at)} seq {seq}', 'corrupt', members)
                             for at, seq in events])

    def subagent_idle(self, a, b, x, outside):
        if not self.subagent:
            return None
        if outside:
            failure = read_gap(self.last_read, 'lastMessage', ('idle',))
            if failure:
                return failure
            if self.last_read is None:
                return gap('lastMessage', self.data['session'], 'absent', ('idle',))
            t, role, kind = self.last_read['last_row']
            return Decision('idle', '12') if source_ns(t) <= x and role == 'assistant' and kind == 'assistant' else None
        failure = read_gap(self.edges_read, 'edges', ('idle',))
        if failure:
            return failure
        if not self.edges_read:
            return gap('edges', self.data['session'], 'absent', ('idle',))
        left = [row for row in self.edges_read if source_ns(row['at_ms']) == a]
        right = [row for row in self.edges_read if source_ns(row['at_ms']) == b]
        if any(row['row_role'] == 'assistant' and row['row_kind'] == 'assistant' for row in left) and any(
                row['row_role'] in PARENT_INPUT_ROLES for row in right):
            return Decision('idle', '12')
        return None

    def ask(self, x):
        failure = read_gap(self.ask_read, 'asks', ('person_wait',))
        if failure:
            return failure
        decisions = []
        for row in self.openings:
            ask_id = row['ask_id']
            at = source_ns(row.get('at_ms', row.get('from_ms')))
            if at > x:
                continue
            failure = read_gap(self.closes_read, 'asks', ('person_wait',))
            if failure:
                return failure
            closes = self.closes[ask_id]
            if not closes:
                decisions.append(gap('asks', ask_id, 'absent', ('person_wait',)))
            elif len(closes) > 1 and x >= min(b for _, b in closes):
                decisions.append(gap('asks', ask_id, 'conflict', ('person_wait',)))
            elif any(inside(span, x) for span in closes):
                decisions.append(Decision('person_wait', '13'))
        failures = [decision for decision in decisions if decision.rule == 'gap']
        return combine_gaps(failures) if failures else next(iter(decisions), None)

    def model(self, a, b):
        if self.version == NEW:
            facts = self.interval_row.get('facts', {'refused':'facts were not read'})
            failure = read_gap(facts, 'facts', MODEL_PARTS)
            if failure:
                return failure
            if any(item[0] == 'model_request_failed' and pair_span(item[-2:]) == (a,b) for item in facts):
                return Decision('failed_model_request', 'fact')
        else:
            failure = read_gap(self.marks_read, 'messages', MODEL_PARTS)
            if failure:
                return failure
            if any(failed_mark(mark) for mark in self.marks[b]):
                return Decision('failed_model_request', '2')
        return Decision('model_work', 'L1')

    def establish(self, state, a, b, wait, targets, x):
        if state == 'model':
            return 'work', self.model(a,b)
        if state == 'tool_work':
            return 'work', Decision('tool_work', 'L1')
        if state == 'stalled':
            return 'stalled', Decision('stalled', 'L1')
        if state == 'residual_gap':
            return 'residual_gap', Decision('residual_gap', 'residual')
        outside = state == 'outside_classifier'
        unmatched = []
        if outside:
            group = state
        else:
            if state == 'interrupted':
                group = 'interrupted'
            elif state in ('message_wait','parked','poll_loop'):
                group = 'waiting'
            else:
                return 'unknown', Decision('unknown', 'L1-unknown', (('intervals', state, 'unrecognized'),))
            failure = read_gap(self.lost_read, 'lostIntervals', ('refused_model_call',))
            if failure:
                return group, failure
            if any(inside(span,x) for span in self.refusals):
                return group, Decision('refused_model_call', '1')
            parts = ('failed_model_request','model_work','idle','interrupted_other') if self.version == OLD else ('idle',)
            failure = read_gap(self.marks_read, 'messages', parts)
            if failure:
                return group, failure
            if self.version == OLD and any(failed_mark(row) for row in self.marks[b]):
                return group, Decision('failed_model_request', '2')
            if state in {'message_wait','parked'} and any(exit_mark(row) for row in self.marks[b]):
                return group, Decision('idle', '4')
            if state == 'interrupted':
                return group, Decision('interrupted_other', '5')
            target = self.targets(wait, targets, a, b, x, unmatched)
            if target is not None:
                return group, target
        result = (self.subscription(x, unmatched) or self.declared(x) or self.legion(x, outside)
                  or self.subagent_idle(a,b,x,outside) or self.ask(x))
        if result is not None:
            return group, result
        original = self.unexplained_source(state, a, b)
        return group, Decision('cause_unknown', '14', ordered_sources([original, *unmatched]))

    def unexplained_source(self, state, a, b):
        if state != 'outside_classifier':
            return 'intervals', f'{state} [{ms_text(a)},{ms_text(b)})', 'absent'
        row = self.interval_row
        if row is not None and ('classified_from' in row or 'classified_to' in row):
            start, end = row.get('classified_from'), row.get('classified_to')
            extent = f'[{start},{end})' if start is not None and end is not None else 'bounds absent'
            return 'set', f'{self.version} coverage {extent}', 'absent'
        start, end = self.span_row['span_from'], self.span_row['span_to']
        end = 'null' if end is None else end
        return 'span', f'[{start},{end})', 'absent'

    def cut_notes(self, decision, x):
        if decision.rule in ('gap','conflict','4','L1','L1-unknown','residual','fact'):
            return ()
        cut = {}
        for at, _, op, value, defect, _ in self.calls:
            if at > x:
                break
            if op == 'cut':
                cut[value] = at
            elif op == UNSUBSCRIBE and value is None and defect is None:
                # A cut call in the same millisecond can still have acted after the reset.
                cut = {tool: start for tool, start in cut.items() if start == at}
        notes = set()
        for tool, at in cut.items():
            label = {'eval':'an eval cell cut at 4,000 characters',
                     'write':'a write cut at 4,000 characters before its path'}[tool]
            if decision.member in ('idle','cause_unknown'):
                notes.add((f'waits on agents ({label} may hold an Envoy call)', 'call'))
            elif decision.subscription is not None and decision.subscription <= at:
                notes.add((f'other activities ({label} may have ended an Envoy subscription)', 'subscription'))
        return tuple(sorted(notes))

    def boundaries(self, a, b, intervals):
        points = {a,b}
        def keep(x):
            if a < x < b:
                points.add(x)
        for _, start, end, _, targets in intervals:
            keep(start)
            keep(end)
            kinds = len({kind for kind, _, _ in targets})
            for rank in range(1,kinds):
                keep(start + ((end-start)*rank+kinds-1)//kinds)
        for at, _, _, _, _, wake in self.calls:
            keep(at)
            if wake is not None:
                keep(wake)
        for span, _, _ in self.tool_spans:
            for x in span:
                keep(x)
        for span in self.refusals:
            for x in span:
                keep(x)
        for rows in (self.events, self.states, self.admission, self.openings):
            for row in rows:
                keep(source_ns(row.get('at_ms',row.get('from_ms'))))
        for spans in self.closes.values():
            for span in spans:
                for x in span:
                    keep(x)
        for pr in self.referenced_prs(intervals):
            if pr in self.prs:
                _, active, merged, occurrences, _, bad = self.prs[pr]
                for span in active:
                    for x in span:
                        keep(x)
                for t in occurrences:
                    keep(t)
                if merged is not None:
                    keep(merged)
                if bad:
                    keep(bad[0])
            for lo, hi, _ in self.attempts[pr]:
                keep(lo)
                keep(min(hi,lo+CI_LIMIT))
        if self.subagent and isinstance(self.last_read,dict) and 'last_row' in self.last_read:
            keep(source_ns(self.last_read['last_row'][0]))
        for name in ('classified_from','classified_to'):
            if self.interval_row.get(name) is not None:
                keep(source_ns(self.interval_row[name]))
        return sorted(points)

    def referenced_prs(self, intervals):
        found = set()
        for at, _, op, value, _, _ in self.calls:
            if op == SUBSCRIBE:
                found.update(pr for topic in value if isinstance(pr := self.filter_topic(topic, at), int))
            elif op == DECLARE and value:
                found.update(wait_prs(value, self.repository))
        for _, _, _, _, targets in intervals:
            found.update(pr for _, pr, _ in self.envoy_target_filters(targets) if isinstance(pr, int))
        return found

    def span(self):
        if refused(self.span_row):
            return None, ('span','read','unread')
        if self.span_row is None:
            return None, ('span',self.data['session'],'absent')
        try:
            start, end = row_span(self.span_row,'span_from','span_to')
            if start > end:
                raise ValueError('reversed span')
        except (KeyError, TypeError, ValueError):
            return None, ('span',self.data['session'],'corrupt')
        lo, hi = max(start,self.window[0]), min(end,self.window[1])
        return (lo,max(lo,hi)), None

    def slices(self, lo, hi):
        if lo == hi:
            return []
        if refused(self.interval_row) or self.interval_row is None:
            source = ('set','read','unread') if refused(self.interval_row) else ('set',self.data['session'],'absent')
            d = Decision('cause_unknown','gap',(source,),tuple(sorted(set(MEMBERS)-{'cause_unknown'})),tuple(sorted(GROUPS)))
            return [Slice(lo,hi,'waiting',d)]
        if self.version not in {OLD, NEW}:
            d = Decision('unknown','L1-unknown',(('set',str(self.version),'unrecognized'),))
            return [Slice(lo,hi,'unknown',d)]
        intervals = sorted((state,source_ns(a),source_ns(b),wait,targets)
                           for state,a,b,wait,targets in self.interval_row['in_window'] if b > a)
        self.undated_direct_targets = sum(
            1 for _, _, _, _, targets in intervals for kind, _, call_id in targets
            if kind == 'envoy' and call_id not in self.call_starts
        )
        classified = self.interval_row.get('classified_from'),self.interval_row.get('classified_to')
        classified = pair_span(classified) if all(t is not None for t in classified) else None
        out = []
        begin = sorted(intervals,key=lambda row:row[1])
        next_interval = 0
        active = []
        for a,b in itertools.pairwise(self.boundaries(lo,hi,intervals)):
            active = [record for record in active if record[2] > a]
            while next_interval < len(begin) and begin[next_interval][1] <= a:
                record = begin[next_interval]
                if record[2] > a:
                    active.append(record)
                next_interval += 1
            if len(active) == 1:
                group, decision = self.establish(*active[0],a)
            elif active:
                group, decision = self.conflict(active,a)
            else:
                state = 'residual_gap' if classified and inside(classified,a) else 'outside_classifier'
                group, decision = self.establish(state,a,b,'',[],a)
            classes = tuple(sorted({cls for span,cls,_ in self.tool_spans if inside(span,a)})) if decision.member == 'tool_work' else ()
            self.append_slice(out,Slice(a,b,group,decision,self.cut_notes(decision,a),classes))
        return out

    def conflict(self, intervals, x):
        ordered = sorted(intervals,key=lambda row:(row[1],row[2],row[0]))
        symbols = [f'{state} [{ms_text(a)},{ms_text(b)})' for state,a,b,_,_ in ordered]
        source = ('intervals',' and '.join(symbols),'conflict')
        groups, members = {'waiting'}, set()
        for record in ordered:
            group, decision = self.establish(*record,x)
            groups.add(group)
            members.update(m for m in unresolved(decision) if m != 'cause_unknown')
        return 'waiting',Decision('cause_unknown','conflict',(source,),tuple(sorted(members)),tuple(sorted(groups)))

    @staticmethod
    def append_slice(out, item):
        if out and dataclasses.replace(out[-1],lo=item.lo,hi=item.hi) == item and out[-1].hi == item.lo:
            out[-1] = dataclasses.replace(out[-1],hi=item.hi)
        else:
            out.append(item)

    def result(self):
        span, failure = self.span()
        pieces = [] if span is None else self.slices(*span)
        keys = {key:self.data.get(key) for key in ('host','session','kind','role','issue')}
        scoped_tools = [(extent,cls,ident) for extent,cls,ident in self.tool_spans if intersect(extent,self.window)]
        tool_classes = {cls for _,cls,_ in scoped_tools}
        result = summarize(keys,pieces,None if span is None else span[1]-span[0],failure,tool_classes,
                           ('toolCalls','read','unread') if refused(self.tools_read) else None)
        result['open_tools'] = self.data.get('open_tools')
        result['open_tools_unknown'] = None if result['open_tools'] is not None else ['toolHours','<window>','unread']
        result['drill'] = drill(pieces,scoped_tools)
        return result


def drill(pieces, tools):
    return [[index, sorted({ident for span,_,ident in tools if intersect(span,(item.lo,item.hi))})]
            for index,item in enumerate(pieces)]


def rank_count(rank, count, lo, hi):
    first = lo + (rank-lo) % count
    return 0 if first >= hi else 1 + (hi-1-first) // count


def ns_map(keys, totals):
    return {key:str(totals[key]) for key in sorted(keys)}


def source_rows(by_key):
    return [[key,list(map(list,ordered_sources(sources)))] for key,sources in sorted(by_key.items())]


def summarize(keys, pieces, elapsed, open_unknown, classes, tool_refusal):
    groups, members, unresolved_time = (collections.Counter() for _ in range(3))
    unknown_members, unknown_groups, may_include = (collections.defaultdict(set) for _ in range(3))
    allocation, cut = collections.Counter(), collections.Counter()
    tool_work_unknown = None
    failed_inside_model = 0
    for item in pieces:
        d = item.decision
        length = item.hi-item.lo
        groups[item.group] += length
        members[d.member] += length
        if d.member in ('cause_unknown','unknown'):
            unresolved_time[(d.member,item.group,d.sources)] += length
        for part in d.unknown:
            unknown_members[part].update(d.sources)
            if part == 'failed_model_request' and item.group == 'work':
                unknown_members['failed_request_in_model'].update(d.sources)
        for group in d.unknown_groups:
            unknown_groups[group].update(d.sources)
        if d.member == 'failed_model_request' and item.group == 'work':
            failed_inside_model += length
        if item.notes:
            may_include[d.member].update(note for note,_ in item.notes)
            for contribution in {counter for _,counter in item.notes if counter is not None}:
                cut[contribution] += length
        if d.member == 'tool_work':
            if not item.classes and tool_work_unknown is None and tool_refusal is None:
                tool_work_unknown = ('toolCalls',ms_text(item.lo),'absent')
            for rank,name in enumerate(item.classes):
                allocation[name] += rank_count(rank,len(item.classes),item.lo,item.hi)
    if open_unknown:
        for name in GROUPS:
            unknown_groups[name].add(open_unknown)
        for name in (*MEMBERS,'failed_request_in_model'):
            unknown_members[name].add(open_unknown)
    for name,sources in unknown_groups.items():
        unknown_members[name].update(sources)
    members['failed_request_in_model'] = failed_inside_model
    parts = {part:None if part in unknown_members else str(groups[part] if part in GROUPS else members[part])
             for part in PARTS}
    total_groups = {name:None if name in unknown_groups else str(groups[name]) for name in sorted(GROUPS)}
    return {**keys,'open_ns':None if elapsed is None else str(elapsed),
            'open_unknown':list(open_unknown) if open_unknown else None,
            'groups':total_groups,'groups_ns':ns_map(GROUPS,groups),'unknown_groups':source_rows(unknown_groups),
            'parts':parts,'sums_ns':ns_map(MEMBERS,members),
            'parts_unknown':source_rows({key:sources for key,sources in unknown_members.items() if key in PARTS}),
            'parts_may_include':[[name,sorted(notes)] for name,notes in sorted(may_include.items()) if name in PARTS],
            'cut_call_ns':str(cut['call']),'cut_subscription_wait_ns':str(cut['subscription']),
            'unknown_time':[[member,group,list(map(list,sources)),str(value)]
                            for (member,group,sources),value in sorted(
                                unresolved_time.items(),key=lambda pair: unknown_time_order(pair[0]))],
            'slices':[piece.wire() for piece in pieces],
            'tools':[[name,None if tool_work_unknown or tool_refusal or open_unknown else str(allocation[name])]
                     for name in sorted(classes)],
            'tools_unknown':list(tool_refusal) if tool_refusal else None,
            'tools_work_unknown':list(tool_work_unknown) if tool_work_unknown else None}


RECORD_KEYS = {
    'host','session','kind','role','issue','open_ns','open_unknown','groups','groups_ns','unknown_groups',
    'parts','sums_ns','parts_unknown','parts_may_include','cut_call_ns','cut_subscription_wait_ns',
    'unknown_time','slices','tools','tools_unknown','tools_work_unknown','open_tools','open_tools_unknown','drill',
}
SUM_FIELDS = {
    'open_ns','open_unknown','groups','groups_ns','unknown_groups','parts','sums_ns','parts_unknown',
    'parts_may_include','cut_call_ns','cut_subscription_wait_ns','unknown_time','tools','tools_unknown',
    'tools_work_unknown',
}


def demand(condition, message):
    if not condition:
        raise ValueError(message)


def ns_value(value, label, nullable=False, signed=False):
    if nullable and value is None:
        return
    pattern = r'(?:0|-?[1-9][0-9]*)' if signed else r'(?:0|[1-9][0-9]*)'
    demand(type(value) is str and re.fullmatch(pattern,value),label + ' must be a canonical decimal ns string')


def columns(row,size,label):
    demand(type(row) is list and len(row) == size,label + ' has the wrong tuple shape')


def keyset(obj,keys,label):
    demand(isinstance(obj,dict),label + ' is not an object')
    difference = obj.keys() ^ set(keys)
    demand(not difference,f'{label} has missing or extra fields {sorted(difference)}')


def source_schema(source,label,nullable=False,credit_path=None):
    if nullable and source is None:
        return
    columns(source,3,label)
    path, key, defect = source
    demand(isinstance(path, str) and path in INPUTS and isinstance(key, str),label + ' has an invalid source triple')
    if credit_path is not None and defect is None:
        demand(path == credit_path,label + ' has an invalid publisher source path')
        pair = json.loads(key)
        demand(type(pair) is list and len(pair) == 2 and all(isinstance(value, str) for value in pair)
               and key == selector_key(*pair) and wire_tokens(pair[1]) is not None,
               label + ' has an invalid publisher source key')
    else:
        demand(isinstance(defect, str) and defect in DEFECTS,label + ' has an invalid source defect')


def array(value,label):
    demand(type(value) is list,label + ' must be an array')
    return value


def sorted_strings(value,label,allowed=None):
    array(value,label)
    demand(all(type(s) is str and (allowed is None or s in allowed) for s in value),label + ' has an invalid string')
    demand(value == sorted(set(value)),label + ' is unordered or has duplicates')


def sources_schema(value,label,credit_path=None):
    array(value,label)
    for source in value:
        source_schema(source,label,credit_path=credit_path)
    if any(source[2] is None for source in value):
        demand(len(value) == 1,label + ' has extra publisher sources')
    demand(value == list(map(list,ordered_sources(map(tuple,value)))),label + ' is unordered or has duplicates')


def typed_rows(value,width,label):
    for row in array(value,label):
        columns(row,width,label)
        yield row


def unique_order(keys,label,order=None):
    demand(keys == sorted(set(keys),key=order),label + ' has unordered or duplicate keys')


def validate(record):
    keyset(record,RECORD_KEYS,'record')
    for field in ('host','session','kind'):
        demand(isinstance(record[field],str) and record[field],field + ' must be nonempty text')
    for field in ('issue','role'):
        demand(record[field] is None or isinstance(record[field],str),field + ' must be text or null')
    for field in ('open_unknown','tools_unknown','tools_work_unknown','open_tools_unknown'):
        source_schema(record[field],field,True)
    ns_value(record['open_ns'],'open_ns',True)
    demand((record['open_ns'] is None) != (record['open_unknown'] is None),'open_ns and open_unknown need complementary evidence')
    demand((record['open_tools'] is None) != (record['open_tools_unknown'] is None),'open_tools and open_tools_unknown need complementary evidence')
    for field in ('cut_call_ns','cut_subscription_wait_ns'):
        ns_value(record[field],field)
    for field,keys,nullable in (('parts',PARTS,True),('groups',GROUPS,True),('sums_ns',MEMBERS,False),('groups_ns',GROUPS,False)):
        keyset(record[field],keys,field)
        for key,value in record[field].items():
            ns_value(value,f'{field}.{key}',nullable)
    for field,keys in (('unknown_groups',GROUPS),('parts_unknown',PARTS),('parts_may_include',PARTS)):
        seen = []
        for name,payload in typed_rows(record[field],2,field):
            demand(name in keys,field + ' has an invalid key')
            seen.append(name)
            if field == 'parts_may_include':
                sorted_strings(payload,field)
            else:
                sources_schema(payload,field)
            demand(payload,field + ' has no evidence for its key')
        unique_order(seen,field)
    unknown_time_keys = []
    for member,group,sources,length in typed_rows(record['unknown_time'],4,'unknown_time'):
        demand(member in ('cause_unknown','unknown') and group in GROUPS,'unknown_time has an invalid member or group')
        sources_schema(sources,'unknown_time sources')
        ns_value(length,'unknown_time')
        unknown_time_keys.append((member,group,tuple(map(tuple,sources))))
    unique_order(unknown_time_keys,'unknown_time',unknown_time_order)
    pieces = []
    for index,row in enumerate(typed_rows(record['slices'],10,'slices')):
        a,b,member,group,rule,sources,missing_members,missing_groups,notes,classes = row
        label = f'slices[{index}]'
        ns_value(a,label + ' start',signed=True)
        ns_value(b,label + ' end',signed=True)
        demand(int(a)<int(b),label + ' has a broken extent')
        demand(member in MEMBERS and group in GROUPS and rule in RULES,label + ' has an invalid member, group or rule')
        credit_path = {'6': 'intervals', '7': 'envoyCalls'}.get(rule) if member in PR_PARTS else None
        sources_schema(sources,label + ' sources',credit_path)
        if credit_path == 'envoyCalls':
            demand(sources and sources[0][2] is None,label + ' lacks affirmative subscription evidence')
        demand(member != 'cause_unknown' or sources, label + ' has no evidence for cause_unknown')
        sorted_strings(missing_members,label + ' unresolved members',MEMBERS)
        sorted_strings(missing_groups,label + ' unresolved groups',GROUPS)
        sorted_strings(classes,label + ' open classes')
        demand(not classes or member == 'tool_work',label + ' has open class evidence outside tool work')
        for note,kind in typed_rows(notes,2,label + ' notes'):
            demand(isinstance(note,str) and kind in ('call','subscription',None),label + ' has invalid notes')
        unique_order([(note,kind or '') for note,kind in notes],label + ' notes')
        pieces.append(Slice(int(a),int(b),group,
                           Decision(member,rule,tuple(map(tuple,sources)),tuple(missing_members),tuple(missing_groups)),
                           tuple(map(tuple,notes)),tuple(classes)))
    tool_classes = []
    for name,work in typed_rows(record['tools'],2,'tools'):
        demand(type(name) is str,'tools has an invalid class')
        ns_value(work,'tools work ns',True)
        tool_classes.append(name)
    unique_order(tool_classes,'tools')
    if record['open_tools'] is not None:
        open_classes = []
        for name,ms,starts in typed_rows(record['open_tools'],3,'open_tools'):
            demand(type(name) is str and type(ms) is int and ms >= 0 and type(starts) is int and starts >= 0,
                   'open_tools has an invalid class, duration or start count')
            open_classes.append(name)
        unique_order(open_classes,'open_tools')
    demand(len(array(record['drill'],'drill'))==len(pieces),'drill has the wrong slice count')
    for index,(number,calls) in enumerate(typed_rows(record['drill'],2,'drill')):
        demand(type(number) is int and number==index,'drill has an invalid slice index')
        sorted_strings(calls,'drill call IDs')
    if record['open_ns'] is None:
        demand(not pieces,'unread open_ns has observed slices')
    else:
        demand(all(left.hi==right.lo for left,right in itertools.pairwise(pieces)),'slices have a hole or overlap')
        extent = pieces[-1].hi-pieces[0].lo if pieces else 0
        demand(extent==int(record['open_ns']),'open_ns differs from slice tiling')
    rebuilt = summarize({},pieces,None if record['open_ns'] is None else int(record['open_ns']),
                        tuple(record['open_unknown'] or ()),set(tool_classes),record['tools_unknown'])
    for field in sorted(SUM_FIELDS):
        for changed in differences(rebuilt[field],record[field],field,1):
            raise ValueError('accounting ' + changed)
    if record['open_ns'] is not None and all(value is not None for value in record['groups'].values()):
        demand(sum(map(int,record['groups'].values()))==int(record['open_ns']),'groups do not sum to open_ns')
    relevant = WAIT_GROUPS | set(WAITS) | {'failed_request_in_model'}
    if all(record['parts'][part] is not None for part in relevant):
        on_left = sum(int(record['parts'][part]) for part in WAIT_GROUPS | {'failed_request_in_model'})
        on_right = sum(int(record['parts'][part]) for part in WAITS if part!='cause_unknown')
        on_right += sum(piece.hi-piece.lo for piece in pieces if piece.decision.member=='cause_unknown' and piece.group in WAIT_GROUPS)
        demand(on_left==on_right,'wait accounting differs, including failed_request_in_model and scoped cause_unknown')
    return pieces


def strict_pairs(pairs):
    values = {}
    for key,value in pairs:
        demand(key not in values,f'duplicate JSON key {key}')
        values[key] = value
    return values


def json_doc(path):
    with open(path,encoding='utf-8') as stream:
        return json.load(stream,object_pairs_hook=strict_pairs)


PUBLISHERS = compile_publishers(json_doc(os.path.join(DATA_DIR, 'envoy-publisher-facts.json')))
PUBLISHER_CLAIMS = tuple(row for row in PUBLISHERS if row.family_claim)


def sha(path):
    with open(path,'rb') as stream:
        return hashlib.file_digest(stream,'sha256').hexdigest()


def pinned(path,digest):
    with open(path,'rb') as stream:
        body = stream.read()
    demand(hashlib.sha256(body).hexdigest()==digest,'sealed input digest differs')
    return body


def json_lines(lines):
    for line in lines:
        yield json.loads(line,object_pairs_hook=strict_pairs)


def membership(path, digest):
    result = set()
    for row in json_lines(io.BytesIO(pinned(path,digest))):
        keyset(row,{'host','session'},'membership row')
        key = row['host'],row['session']
        demand(all(isinstance(val,str) and val for val in key) and key not in result,'invalid or duplicate membership key')
        result.add(key)
    demand(result,'UNKNOWN: sealed membership enumerated no sessions')
    return result

def write_json(path,value):
    with open(path,'w',encoding='utf-8') as stream:
        json.dump(value,stream,sort_keys=True,indent=2,ensure_ascii=True)
        stream.write('\n')


def differences(expected,actual,label,limit=20):
    if type(expected) is not type(actual):
        yield f'{label}: type differs ({type(expected).__name__}, {type(actual).__name__})'
    elif isinstance(expected,dict):
        for key in sorted(expected.keys() | actual.keys()):
            if key not in expected or key not in actual:
                yield f'{label}.{key}: field missing'
            else:
                yield from itertools.islice(differences(expected[key],actual[key],f'{label}.{key}',limit),limit)
    elif isinstance(expected,list):
        if len(expected)!=len(actual):
            yield f'{label}: length differs ({len(expected)}, {len(actual)})'
        for index,(a,b) in enumerate(zip(expected,actual)):
            yield from itertools.islice(differences(a,b,f'{label}[{index}]',limit),limit)
    elif expected!=actual:
        yield f'{label}: expected {expected!r}, observed {actual!r}'


def validate_document(path,keys,out,side):
    records = {}
    with open(path,encoding='utf-8') as stream:
        for line_num,line in enumerate(stream,1):
            location = f'{side} line {line_num}'
            try:
                record = json.loads(line,object_pairs_hook=strict_pairs)
                key = record['host'],record['session']
                location = f'{side} session {key!r}'
                demand(key in keys,'session key is outside membership')
                demand(key not in records,'duplicate session key')
                records[key] = record
                validate(record)
            except (ValueError,TypeError,KeyError) as exc:
                out.append(f'{location}: {exc}')
                if len(out)>=20:
                    break
    for key in itertools.islice(sorted(keys-records.keys()),max(0,20-len(out))):
        out.append(f'{side} session {key!r}: missing from ledger')
    return records


def tally(records):
    parts = collections.defaultdict(lambda:{'known':0,'unknown':0,'ns':0})
    inputs, rules = collections.Counter(),collections.Counter()
    for record in records.values():
        for name,ns in record['parts'].items():
            fields = parts[name]
            fields['known' if ns is not None else 'unknown'] += 1
            fields['ns'] += int(ns or '0')
        for row in record['slices']:
            rules[row[4]] += 1
            inputs.update({source[0] for source in row[5]})
    for fields in parts.values():
        fields['ns'] = str(fields['ns'])
    return dict(parts),dict(inputs),dict(rules)


def field_count(value):
    if isinstance(value,dict):
        return len(value)+sum(field_count(v) for v in value.values())
    if isinstance(value,list):
        return len(value)+sum(field_count(v) for v in value)
    return 1


def compare(args):
    verify_imports()
    _, _, keys, _, _ = capture(args)
    failures = []
    expected = validate_document(args.expected,keys,failures,'expected')
    actual = validate_document(args.actual,keys,failures,'actual')
    fields,slices = 0,0
    if not failures:
        for key in sorted(keys):
            left,right = expected[key],actual[key]
            fields += field_count(left)
            slices += len(left['slices'])
            failures.extend(itertools.islice(differences(left,right,f'session {key!r}'),20-len(failures)))
            if len(failures)>=20:
                break
    parts,reasons,rules = tally(expected) if not failures else ({},{},{})
    write_json(args.out,{'sessions':len(expected),'fields_compared':fields,'slices_compared':slices,'differences':failures[:20],
                         'parts':parts,'reason_inputs':reasons,'rule_counts':rules})
    if failures:
        print('comparison rejected; see the private receipt')
        return 1
    print(f'sessions {len(keys)}, fields compared {fields}, slices compared {slices}, 0 differences')
    return 0


def verify_imports():
    with open(__file__,encoding='utf-8') as stream:
        tree = ast.parse(stream.read(),filename=os.path.basename(__file__))
    imported = set()
    for item in ast.walk(tree):
        if isinstance(item, ast.Import):
            imported.update(entry.name for entry in item.names)
        elif isinstance(item,ast.ImportFrom):
            imported.add(item.module)
    demand(imported==IMPORTS,'oracle imports differ from the approved standard-library list')


def fixture_mismatches(case, record, mutate):
    wanted_fields = dict(case.get('fields',{}))
    wanted_points = [list(point) for point in case.get('points',[])]
    if mutate:
        if wanted_points:
            point = wanted_points[0]
            point[1] = 'idle' if point[1]!='idle' else 'build_wait'
        else:
            first = next(iter(wanted_fields))
            wanted_fields[first] = '1' if wanted_fields[first]!='1' else '2'
    for path,value in wanted_fields.items():
        seen = record
        for key in path.split('.'):
            seen = seen[key]
        yield from differences(value,seen,path)
    for timestamp,member,rule,sources in wanted_points:
        point = int(timestamp)
        item = next((row for row in record['slices'] if int(row[0])<=point<int(row[1])),None)
        observed = [item[2],item[4],item[5]] if item is not None else None
        yield from differences([member,rule,sources],observed,f'slice at {timestamp} ns')


def topic_fixture_cases(corpus):
    for ident, topic, expected, *overrides in corpus.get('topic_cases', []):
        without_idle = expected in ('unknown', 'corruptWithoutIdle')
        if expected == 'corruptWithoutIdle':
            expected = 'corrupt'
        options = overrides[0] if overrides else {}
        segment, repetitions = options.get('repeat', ('', 0))
        topic += segment * repetitions + options.get('suffix', '')
        publication = exact(options['publication']) // MS if 'publication' in options else None
        call_ms = publication + options['call_offset_ms'] if publication is not None else 0
        from_ms = publication + 100 if publication is not None else 0
        to_ms = from_ms + 2000
        start, end = map(str, (from_ms * MS, to_ms * MS))
        queue = [{'pr': options.get('pr', 7), 'queue': [[from_ms, to_ms]]}]
        if 'other_queue' in options:
            queue.append(options['other_queue'])
        for path, rule, label in (('direct', '6', 'intervals'), ('subscription', '7', 'envoyCalls')):
            rows = {'repository': options.get('repository', 'example/project'), 'pullRequestSpans': queue,
                    'kind': options.get('kind', corpus['base']['kind'])}
            if publication is not None:
                rows.update(window_ns=[start, end], span={'span_from': from_ms, 'span_to': to_ms})
            intervals = {**corpus['base']['intervals'], 'classified_from': from_ms, 'classified_to': to_ms}
            ident_for_path = 'direct-0' if path == 'direct' else 'subscribe-0'
            if path == 'direct':
                rows['intervals'] = {**intervals, 'in_window': [
                    ['message_wait', from_ms, to_ms, 'envoy', [['envoy', topic, ident_for_path]]]
                ]}
                rows['calls'] = [{'call_id': ident_for_path, 'newest': ['unknown-tool', call_ms, False, '{}', False]}]
            else:
                rows['intervals'] = {**intervals, 'in_window': [
                    ['message_wait', from_ms, to_ms, 'unknown', []]
                ]}
                rows['calls'] = [{'call_id': ident_for_path, 'newest': [
                    'envoy_subscribe', call_ms, False, json.dumps({'topics': [topic]}), False
                ]}]
            witness = [label, json.dumps([ident_for_path, topic], ensure_ascii=False, separators=(',', ':')), 'unrecognized']
            fallback_sources = sorted([witness, ['intervals', f'message_wait [{from_ms},{to_ms})', 'absent']])
            credit = [[label, json.dumps([ident_for_path, topic], ensure_ascii=False, separators=(',', ':')), None]]
            member, rule, sources = {
                'queue': ('merge_queue_wait', rule, credit),
                'ci': ('ci_wait', rule, credit),
                'dispatch': ('agent_wait', rule, credit),
                'agent': ('agent_wait', rule, credit),
                'idle': ('idle', '10', []),
                'unknown': ('cause_unknown', '14', fallback_sources),
                'missing': ('cause_unknown', 'gap', [['pullRequests', 'pull request 8', 'absent']]),
                'absent': ('cause_unknown', 'gap', [[label, topic, 'absent']]),
                'corrupt': ('cause_unknown', 'gap', [[label, topic, 'corrupt']]),
            }[expected]
            if without_idle:
                rows['kind'] = 'other'
            if expected == 'ci':
                rows['pullRequestSpans'] = [{'pr': 7, 'active': [[from_ms, to_ms]]}]
                rows['ciRuns'] = [{'pull_request': 7, 'run_id': 'example-run', 'run_attempt': 1,
                                   'from_ms': from_ms, 'to_ms': to_ms}]
            missing = ['agent_wait', 'ci_wait', 'merge_queue_wait'] if rule == 'gap' else []
            fields = {'sums_ns.merge_queue_wait': '0', 'sums_ns.agent_wait': '0', 'sums_ns.idle': '0',
                      'sums_ns.cause_unknown': '0', f'sums_ns.{member}': str((to_ms - from_ms) * MS),
                      'slices': [[start, end, member, 'waiting', rule, sources, missing, [], [], []]]}
            yield {'id': f'{ident}-{path}', 'rows': rows, 'fields': fields,
                   'points': [[ns, member, rule, sources] for ns in (start, str(to_ms * MS - 1))]}


def check(args):
    verify_imports()
    corpus = json_doc(args.cases)
    cases = [*corpus['cases'], *topic_fixture_cases(corpus)]
    demand(cases and len({case['id'] for case in cases})==len(cases),'fixture IDs are absent or duplicated')
    failed = 0
    for case in cases:
        try:
            record = Session({**corpus['base'],**case['rows'],'synthetic':True}).result()
            validate(record)
            mismatches = list(fixture_mismatches(case,record,args.mutate_expected))
            if mismatches:
                failed += 1
                print(case['id'] + ': ' + mismatches[0])
        except (KeyError,TypeError,ValueError) as exc:
            failed += 1
            print(case['id'] + ': invalid fixture result: ' + str(exc))
    print(f'fixture cases {len(cases)}, mismatches {failed}')
    return int(failed != 0)


SQL_STRING = r"'(?:''|\\.|[^'\\])*'"
BATCH_QUERY = re.compile(r'b(\d+)-(.+)\Z')
ROW_SOURCES = {
    'spans':'span','intervals':'intervals','marks':'marks','edges':'edges','last':'last',
    'calls':'calls','jobs':'jobs','call-classes':'callClasses','tool-calls':'toolCalls',
    'worker-events':'workerEvents','state-changes':'stateChanges','lost-intervals':'lostIntervals',
    'ask-openings':'askOpenings',
}
ONE_ROW = {'span','intervals','last'}
GLOB_NAMES = {'facts-column','global-pr-numbers','global-pr-spans','global-ci-runs','global-admission','tool-hours'}


@dataclasses.dataclass(frozen=True)
class Request:
    name: str
    sql: str
    parameters: dict
    record: dict

    @classmethod
    def verify(cls, record):
        name = record['name']
        keyed = pinned(record['statement'],record['key_sha256'])
        parameter_hash = record['parameters_sha256']
        parameters = {}
        if parameter_hash is not None:
            keyed,sep,tail = keyed.rpartition(b'\n-- ')
            demand(bool(sep) and hashlib.sha256(tail).hexdigest()==parameter_hash,name + ': parameter digest differs')
            parameters = json.loads(tail,object_pairs_hook=strict_pairs)
        demand(hashlib.sha256(keyed).hexdigest()==record['sql_sha256'],name + ': statement digest differs')
        demand(record['status']=='response',name + ': sealed request has no answer')
        return cls(name,keyed.decode('utf-8'),parameters,record['answer'] | {'path':record['response']})

    def rows(self):
        answer = self.record
        n = 0
        fields = collections.Counter()
        with open(answer['path'],'rb') as stream:
            demand(hashlib.file_digest(stream,'sha256').hexdigest()==answer['sha256'],self.name + ': response digest differs')
            demand(stream.tell()==answer['bytes'],self.name + ': response size differs')
            stream.seek(0)
            for line in stream:
                if not line.strip():
                    continue
                row = json.loads(line,object_pairs_hook=strict_pairs)
                demand(isinstance(row,dict),self.name + ': answer must contain objects')
                fields.update(row.keys())
                n += 1
                yield row
        demand(n==answer['rows'] and dict(fields)==answer['fields'],self.name + ': response inventory differs')
        demand(answer['status']==('answered' if n else 'empty'),self.name + ': answer status differs')

    def raw_keys(self, expression):
        match = re.search(expression + r'\s+IN\s*\(\s*',self.sql,re.I)
        if match is None:
            return None
        return self.sql[match.end():]

    def session_keys(self):
        text = self.raw_keys(r'\(\s*(?:\w+\.)?host\s*,\s*(?:\w+\.)?session_id\s*\)')
        if text is None:
            return None
        row = re.compile(r'\(\s*(' + SQL_STRING + r')\s*,\s*(' + SQL_STRING + r')\s*\)\s*(,?)\s*')
        keys, at = set(), 0
        while match := row.match(text,at):
            key = sql_string(match[1]),sql_string(match[2])
            demand(key not in keys,self.name + ': duplicated requested session')
            keys.add(key)
            at = match.end()
            if not match[3]:
                return keys
        demand(not keys and text.startswith(')'),self.name + ': invalid requested session scope')
        return keys

    def scalar_keys(self, expression, numeric=False):
        text = self.raw_keys(expression)
        if text is None:
            return None
        token = r'\d+' if numeric else SQL_STRING
        row = re.compile('(' + token + r')\s*(,?)\s*')
        result, at = set(), 0
        while match := row.match(text,at):
            result.add(int(match[1]) if numeric else sql_string(match[1]))
            at = match.end()
            if not match[2]:
                return result
        demand(not result and text.startswith(')'),self.name + ': invalid requested scalar scope')
        return result

    def lower(self, column):
        match = re.search(r'\b' + column + r'\s*>=\s*fromUnixTimestamp64Milli\(toInt64\((-?\d+)\)',self.sql)
        demand(match is not None,self.name + ': no verified lower bound')
        return source_ns(int(match[1]))


def sql_string(token):
    return re.sub(r"''|\\(.)",lambda m:m[1] if m[1] is not None else "'",token[1:-1])


def sealed_requests(path, digest):
    manifest = json.loads(pinned(path,digest),object_pairs_hook=strict_pairs)
    requests = {}
    for record in manifest['queries']:
        entry = Request.verify(record)
        demand(entry.name not in requests,'duplicate sealed request name')
        requests[entry.name] = entry
    demand(GLOB_NAMES <= requests.keys(),'sealed request set lacks a required global query')
    demand(all(name in GLOB_NAMES or BATCH_QUERY.fullmatch(name) for name in requests),'unknown sealed request name')
    return manifest,requests


def receipt_identity(requests):
    return {name:request.record['sha256'] for name,request in sorted(requests.items())}


def source_layout(manifest, requests, keys):
    ties_meta = manifest['ties']
    ties = json.loads(pinned(ties_meta['path'],ties_meta['sha256']),object_pairs_hook=strict_pairs)
    by_session = {row['session']:row for row in ties}
    demand(len(ties)==len(by_session)==len(keys) and {key[1] for key in keys}==by_session.keys(),
           'the independently scoped ties do not name the sealed session set')
    by_key = {key:by_session[key[1]] for key in keys}
    indexes = sorted({int(match[1]) for name in requests if (match := BATCH_QUERY.fullmatch(name))})
    demand(indexes and indexes==list(range(len(indexes))),'sealed capture has missing batch indexes')
    batches, seen = [], set()
    for index in indexes:
        prefix = f'b{index}-'
        local = {name.removeprefix(prefix):value for name,value in requests.items() if name.startswith(prefix)}
        normalized = {re.sub(r'^(call-classes)-\d+$',r'\1',name) for name in local}
        demand(normalized==ROW_SOURCES.keys(),prefix + 'unexpected batch source families')
        asked = local['intervals'].session_keys()
        demand(asked and asked<=keys and not asked & seen,prefix + 'unexpected interval request scope')
        seen.update(asked)
        batches.append((asked,local))
    demand(seen==keys,'batched interval requests differ from sealed membership')
    return by_key,batches


def capture(args):
    manifest,requests = sealed_requests(args.manifest,args.manifest_sha256)
    keys = membership(args.membership,args.membership_sha256)
    cohort = manifest['population']
    members = json.loads(pinned(cohort['path'],cohort['sha256']),object_pairs_hook=strict_pairs)
    demand(type(members) is list and len(members)==len(set(members))==cohort['sessions']==len(keys)
           and set(members)=={session for _,session in keys},'membership keys differ from the sealed population')
    ties,batches = source_layout(manifest,requests,keys)
    return manifest,requests,keys,ties,batches


def tool_window(request):
    return tuple(source_ns(request.parameters[key]) for key in ('from','to'))


def measured_tools(request, keys):
    totals = collections.defaultdict(lambda:collections.defaultdict(lambda:[0,0]))
    measured = tool_window(request)
    for row in request.rows():
        key = row['host'],row['sessionId']
        if key not in keys:
            continue
        demand(inside(measured,source_ns(row['hour'])) and type(row['ms']) is int and type(row['calls']) is int,
               'invalid companion tool-hour row')
        values = totals[key][row['class']]
        values[0] += row['ms']
        values[1] += row['calls']
    return {key:[[name,*values] for name,values in sorted(classes.items())] for key,classes in totals.items()}


def closed_window(args):
    window = exact(args.window_from),exact(args.window_to)
    demand(window[0] < window[1],'window requires from < to')
    return window


def replay_window(window, full):
    demand(full[0]<=window[0]<window[1]<=full[1],'window is not contained in the sealed cache extent')


def disposition_keys(rows, label):
    entries = {}
    for row in rows:
        key = row['host'],row['session'],row['callId']
        demand(all(type(item) is str and item for item in key),label + ': invalid call key')
        demand(key not in entries,label + ': duplicate call key')
        entries[key] = row
    return entries


def verified_dispositions(outcomes_path, dispositions_path, review_path, manifest_digest):
    review = json_doc(review_path)
    keyset(review,{'manifest_sha256','outcomes_sha256','dispositions_sha256'},'independent call disposition review')
    demand(review['manifest_sha256']==manifest_digest,'call disposition review uses another source capture')
    proof = json.loads(pinned(outcomes_path,review['outcomes_sha256']),object_pairs_hook=strict_pairs)
    demand(proof['manifest_sha256']==manifest_digest and proof['rows_scanned']>0 and proof['search']['files_read']>0,
           'UNKNOWN: call outcome audit is empty or uses another source capture')
    demand(not proof['proved_outcomes'],'population response lacks revision fields for approved revision outcome proof')
    rows = json.loads(pinned(dispositions_path,review['dispositions_sha256']),object_pairs_hook=strict_pairs)
    listed = disposition_keys(proof['envoy_text_calls'],'outcome inventory')
    entries = disposition_keys(rows,'call dispositions')
    demand(entries.keys()==listed.keys() and entries,'call disposition keys differ from outcome inventory')
    names = {'host','session','callId'}
    for key,row in entries.items():
        fields = row.keys()-names
        if fields=={'op','topics'}:
            topics = row['topics']
            demand(row['op'] in DIRECT and (topic_list(topics) or
                   (row['op'] == UNSUBSCRIBE and topics is None)), 'invalid operation disposition')
        elif fields=={'cut'}:
            demand(row['cut'] is True and listed[key]['cut'] is True,'invalid cut disposition')
        elif fields in ({'no_call'},{'unparsed'}):
            value = row[next(iter(fields))]
            demand(isinstance(value,str) and value,'missing disposition reason')
        else:
            raise ValueError('call disposition must have exactly one supported shape')
    return proof,listed,entries,review



def dispositions(args):
    verify_imports()
    _, _, entries, _ = verified_dispositions(args.outcomes,args.dispositions,args.disposition_review,args.manifest_sha256)
    print(f'call dispositions {len(entries)}')
    return 0


def repository_scope(request):
    match = re.search(r'\brepo\s*=\s*(' + SQL_STRING + ')',request.sql)
    demand(match is not None,'PR span request has no verified repository scope')
    return sql_string(match[1])


def globals_for_window(requests, keys, window, full):
    repo = repository_scope(requests['global-pr-spans'])
    demand(list(requests['facts-column'].rows())==[{'n':0}],'unexpected facts-column cache contract')
    pr_numbers = {row['pr'] for row in requests['global-pr-numbers'].rows()}
    pr_request = requests['global-pr-spans']
    ci_request = requests['global-ci-runs']
    demand(pr_request.scalar_keys(r'\bpr',True)==pr_numbers and ci_request.scalar_keys(r'\bpull_request',True)==pr_numbers,
           'global PR request scope differs from sealed PR numbers')
    floor_lo = window[0]//MS*MS
    ceil_hi = -(-window[1]//MS)*MS
    prs = []
    for row in pr_request.rows():
        demand(row['pr'] in pr_numbers,'PR span outside requested scope')
        spans = [q for q in row['queue'] if bound(q[1]) > floor_lo]
        prs.append({**row,'queue':spans})
    attempts = []
    for row in ci_request.rows():
        demand(row['pull_request'] in pr_numbers,'CI attempt outside requested PR scope')
        if floor_lo-CI_LIMIT <= source_ns(row['from_ms']) < ceil_hi:
            attempts.append(row)
    admission_request = requests['global-admission']
    admission = [row for row in admission_request.rows() if source_ns(row['at_ms']) < ceil_hi]
    tools = measured_tools(requests['tool-hours'],keys)
    return {'repository':repo,'pullRequestSpans':prs,'ciRuns':attempts,'admission':admission,
            'admission_covered_from':admission_request.lower('at'),'legacy_calls':True,
            'captured_now':full[1]}, tools


def scoped_lost(batches, ties):
    all_rows = collections.defaultdict(dict)
    covered = set()
    for asked,local in batches:
        request = local['lost-intervals']
        pattern = (r'\bsession_lost_intervals_public\s*\(\s*issue\s*=\s*('
                   + SQL_STRING + r")\s*,\s*session\s*=\s*''\s*\)")
        issues = {sql_string(token) for token in re.findall(pattern,request.sql)}
        expected = {ties[key]['issue'] for key in asked if ties[key]['issue'] is not None}
        demand(issues<=expected,request.name + ': lost-interval request names an issue outside its batch scope')
        covered.update(issues)
        for row in request.rows():
            key = row['host'],row['session_id']
            if key in ties:
                identity = row['from_ms'],row['to_ms'],tuple(sorted(set(row['causes'])))
                all_rows[key][identity] = row
    return {key:list(all_rows[key].values()) if tie['issue'] in covered
            else {'refused':'not read for this issue'} for key,tie in ties.items()}


def local_batch(asked, local, ties, window, proof_keys, entries, consumed):
    lo,hi = window
    ceil_hi = -(-hi//MS)*MS
    floor_lo = lo//MS*MS
    contexts = {key:{} for key in asked}
    sessions = {key[1]:key for key in asked}
    issue_rows = collections.defaultdict(list)
    known_issues = {ties[key]['issue'] for key in asked}
    call_count = 0
    for family,request in sorted(local.items()):
        normalized = re.sub(r'^(call-classes)-\d+$',r'\1',family)
        if normalized=='lost-intervals':
            continue
        source = ROW_SOURCES[normalized]
        query_keys = request.session_keys()
        scalar = None
        if source in ('workerEvents','askOpenings','stateChanges'):
            term = {'workerEvents':'session','askOpenings':'actor_id','stateChanges':'issue_key'}[source]
            scalar = request.scalar_keys(r'\b'+term)
            demand(scalar is not None,request.name + ': no verified requested scope')
            if source!='stateChanges':
                demand(scalar <= sessions.keys(),request.name + ': session scope is outside batch membership')
        if query_keys is not None:
            demand(query_keys <= asked,request.name + ': session scope is outside batch membership')
        if source=='stateChanges':
            for row in request.rows():
                issue = row['issue_key']
                demand(issue in scalar and issue in known_issues,request.name + ': row outside requested issues')
                if source_ns(row['at_ms']) < ceil_hi:
                    issue_rows[issue].append(row)
            for key in asked:
                issue = ties[key]['issue']
                if ties[key]['kind']=='worker':
                    contexts[key][source] = issue_rows[issue] if issue in scalar else {'refused':'not read for this issue'}
            continue
        if scalar is not None:
            scoped = {sessions[session] for session in scalar if session in sessions}
        elif query_keys is not None:
            scoped = query_keys
        else:
            raise ValueError(request.name + ': no verified requested session scope')
        if source not in ONE_ROW:
            for key in scoped:
                contexts[key].setdefault(source,[])
        class_ids = None
        if source=='callClasses':
            class_ids = request.scalar_keys(r'\bcall_id')
            demand(class_ids is not None,request.name + ': class request has no verified call IDs')
            for key in scoped:
                contexts[key].setdefault('classes_asked',set()).update(class_ids)
        elif source=='jobs':
            covered_from = request.lower('ts')
            for key in scoped:
                contexts[key]['jobs_covered_from'] = covered_from
        for row in request.rows():
            if source=='workerEvents':
                key = sessions.get(row['session'])
            elif source=='askOpenings':
                key = sessions.get(row.get('actor_id',row.get('session')))
            else:
                key = row['host'],row['session_id']
            if source=='calls':
                call_count += 1
            demand(key in scoped,request.name + ': row was outside the requested session scope')
            if class_ids is not None:
                demand(row['call_id'] in class_ids,request.name + ': row was outside the requested call ID scope')
            context = contexts[key]
            if source=='intervals':
                intersecting = [item for item in row['in_window']
                                if source_ns(item[2]) > floor_lo and source_ns(item[1]) < ceil_hi]
                row = {**row,'in_window':intersecting}
            elif source=='toolCalls':
                a,b = row_span(row)
                if b<=floor_lo or a>=ceil_hi:
                    continue
            elif source in {'jobs','workerEvents','askOpenings'}:
                t = row.get('at_ms',row.get('from_ms'))
                if source_ns(t) >= ceil_hi:
                    continue
            if source=='calls':
                call_key = *key,row['call_id']
                tool,_,_,text,is_cut = row['newest']
                named = tool in ('eval','write') and NAMES.search(text) is not None
                demand(named==(call_key in proof_keys),request.name + ': outcome inventory differs from retained call text')
                if named:
                    given = proof_keys[call_key]
                    demand(call_key not in consumed and tool==given['tool'] and bool(is_cut)==given['cut'],
                           request.name + ': duplicate or changed named call evidence')
                    consumed.add(call_key)
                    context.setdefault('dispositions',{})[row['call_id']] = entries[call_key]
            if source in ONE_ROW:
                demand(source not in context,request.name + ': multiple rows for a singleton source')
                context[source] = row
            else:
                context[source].append(row)
        if source in {'marks','edges','last','calls','jobs','toolCalls','workerEvents','askOpenings'}:
            for key in asked-scoped:
                if source in ('edges','last') and ties[key]['kind']!='subagent':
                    continue
                if source=='workerEvents' and ties[key]['kind']!='worker':
                    continue
                contexts[key].setdefault(source,{'refused':'not read for this session'})
    for context in contexts.values():
        context.setdefault('callClasses',{'refused':'not read for this session'})
    return contexts,call_count


def population(args):
    verify_imports()
    _,requests,keys,ties,batches = capture(args)
    window = closed_window(args)
    full = tool_window(requests['tool-hours'])
    replay_window(window,full)
    proof,listed,entries,review = verified_dispositions(args.outcomes,args.dispositions,args.disposition_review,
                                                       args.manifest_sha256)
    global_sources,tools = globals_for_window(requests,keys,window,full)
    lost = scoped_lost(batches,ties)
    consumed, scanned, sessions, undated_direct_targets = set(), 0, 0, 0
    placeholder = args.out+'.incomplete'
    with open(placeholder,'w',encoding='utf-8') as output:
        for asked,local in batches:
            contexts,count = local_batch(asked,local,ties,window,listed,entries,consumed)
            scanned += count
            for key in sorted(asked):
                host,session = key
                data = {**global_sources,**ties[key],**contexts[key],'host':host,'session':session,
                        'window_ns':window,'lostIntervals':lost[key],
                        'open_tools':tools.get(key,[]) if window==full else None}
                try:
                    session_oracle = Session(data)
                    record = session_oracle.result()
                    undated_direct_targets += session_oracle.undated_direct_targets
                    validate(record)
                except (KeyError,TypeError,ValueError) as exc:
                    raise ValueError(f'session {key!r}: {exc}') from exc
                output.write(json.dumps(record,sort_keys=True,separators=(',',':'))+'\n')
                sessions += 1
    demand(consumed==listed.keys() and scanned==proof['rows_scanned'],'call inventory did not cover replayed source rows')
    demand(sessions==len(keys),'expected population omitted sealed keys')
    os.replace(placeholder,args.out)
    write_json(args.out+'.evidence.json',
               {**review,'membership_sha256':args.membership_sha256,'response_sha256':receipt_identity(requests),
                'output_sha256':sha(args.out),'window_ns':list(map(str,window))})
    print(f'sessions {sessions}, sealed source requests {len(requests)}, call dispositions {len(consumed)}')
    print(f'direct Envoy target records without a call start: {undated_direct_targets}')
    return 0


def verify_ledger_binding(evidence_path, ledger, expected_response_digests, window, args):
    receipt = json_doc(evidence_path)
    demand(receipt.get('manifest_sha256')==args.manifest_sha256,'ledger uses a different source manifest')
    demand(receipt.get('response_sha256')==expected_response_digests,'ledger uses different sealed response evidence')
    demand(receipt.get('output_sha256')==sha(ledger),'ledger digest differs from its source evidence')
    if 'membership_sha256' in receipt:
        demand(receipt['membership_sha256']==args.membership_sha256,'ledger uses a different membership')
    if 'window_ns' in receipt:
        demand(receipt['window_ns']==list(map(str,window)),'ledger evidence has a different window')


def drill_sources(batches):
    rows = {}
    for asked,local in batches:
        request = local['tool-calls']
        scoped = request.session_keys()
        demand(scoped is not None and scoped <= asked,request.name + ': invalid tool session scope')
        for key in scoped:
            rows[key] = []
        for row in request.rows():
            key = row['host'],row['session_id']
            demand(key in scoped,request.name + ': tool row was outside the requested session scope')
            extent = row_span(row)
            demand(extent[0]<extent[1],request.name + ': invalid tool extent')
            rows[key].append((extent,row['class'],row['call_id']))
    return rows


def output_slices(record):
    for lo,hi,member,group,rule,sources,missing_members,missing_groups,notes,classes in record['slices']:
        yield Slice(int(lo),int(hi),group,
                    Decision(member,rule,tuple(map(tuple,sources)),tuple(missing_members),tuple(missing_groups)),
                    tuple(map(tuple,notes)),tuple(classes))


def cut_slices(pieces, window):
    for piece in pieces:
        if extent := intersect((piece.lo,piece.hi),window):
            yield dataclasses.replace(piece,lo=extent[0],hi=extent[1])


def compare_partitions(clipped, narrow, label):
    if not clipped or not narrow:
        if bool(clipped)!=bool(narrow):
            yield label + ': one partition has no slices'
        return
    if clipped[0].lo!=narrow[0].lo or clipped[-1].hi!=narrow[-1].hi:
        yield label + ': clipped and narrow partitions have different extents'
        return
    p = q = 0
    while p<len(clipped) and q<len(narrow):
        wide_piece, narrow_piece = clipped[p],narrow[q]
        lo,hi = max(wide_piece.lo,narrow_piece.lo),min(wide_piece.hi,narrow_piece.hi)
        wide_wire = dataclasses.replace(wide_piece,lo=lo,hi=hi).wire()
        narrow_wire = dataclasses.replace(narrow_piece,lo=lo,hi=hi).wire()
        fields = ('lo','hi','member','group','rule','sources','unresolved_members','unresolved_groups','notes','classes')
        for index,field in enumerate(fields):
            yield from differences(wide_wire[index],narrow_wire[index],f'{label}[{lo},{hi}).{field}')
        p += wide_piece.hi==hi
        q += narrow_piece.hi==hi


def check_tool_views(record, pieces, window, full, tool_rows, measured, label):
    scoped = [row for row in (tool_rows or ()) if intersect(row[0],window)]
    reason = None if tool_rows is not None else ('toolCalls','read','unread')
    totals = measured if window==full else None
    for field,wanted in {
        'drill':drill(pieces,scoped),
        'open_tools':totals,
        'open_tools_unknown':None if totals is not None else ['toolHours','<window>','unread'],
        'tools_unknown':list(reason) if reason else None,
        'tool_classes':sorted({cls for _,cls,_ in scoped}),
    }.items():
        observed = [name for name,_ in record['tools']] if field=='tool_classes' else record[field]
        yield from differences(wanted,observed,label + '.' + field)


def clip_session(left, right, full, window, tool_rows, measured, label):
    wide_pieces = list(output_slices(left))
    narrow_pieces = list(output_slices(right))
    for side,pieces,extent in (('full',wide_pieces,full),('narrow',narrow_pieces,window)):
        if pieces and (pieces[0].lo<extent[0] or pieces[-1].hi>extent[1]):
            yield f'{label} {side}.slices: observed extent is outside its window'
            return
    kept = list(cut_slices(wide_pieces,window))
    yield from compare_partitions(kept,narrow_pieces,label + ' slices')
    open_unknown = left['open_unknown']
    elapsed = None if open_unknown else sum(piece.hi-piece.lo for piece in kept)
    scoped = [row for row in (tool_rows or ()) if intersect(row[0],window)]
    reason = None if tool_rows is not None else ('toolCalls','read','unread')
    rebuilt = summarize({},kept,elapsed,open_unknown,{cls for _,cls,_ in scoped},reason)
    for field in ('kind','role','issue'):
        yield from differences(left[field],right[field],label + '.' + field)
    for field in sorted(SUM_FIELDS):
        yield from differences(rebuilt[field],right[field],label + '.' + field)
    yield from check_tool_views(left,wide_pieces,full,full,tool_rows,measured,label + ' full')
    yield from check_tool_views(right,narrow_pieces,window,full,tool_rows,measured,label + ' narrow')


def clip(args):
    verify_imports()
    _,requests,keys,_,batches = capture(args)
    full = tool_window(requests['tool-hours'])
    window = closed_window(args)
    replay_window(window,full)
    expected_response_digests = receipt_identity(requests)
    verify_ledger_binding(args.full_evidence,args.full,expected_response_digests,full,args)
    verify_ledger_binding(args.narrow_evidence,args.narrow,expected_response_digests,window,args)
    for name,request in requests.items():
        demand(sha(request.record['path'])==expected_response_digests[name],name + ': response digest differs')
    failures = []
    wide = validate_document(args.full,keys,failures,'full')
    narrow = validate_document(args.narrow,keys,failures,'narrow')
    sessions = slices = 0
    if not failures:
        tools = drill_sources(batches)
        measured = measured_tools(requests['tool-hours'],keys)
        for key in sorted(keys):
            left,right = wide[key],narrow[key]
            failures.extend(itertools.islice(clip_session(left,right,full,window,tools.get(key),
                                                          measured.get(key,[]),f'session {key!r}'),
                                              20-len(failures)))
            sessions += 1
            slices += len(right['slices'])
            if len(failures)>=20:
                break
    write_json(args.out,{'sessions':sessions,'narrow_slices':slices,'differences':failures,
                         'manifest_sha256':args.manifest_sha256,'membership_sha256':args.membership_sha256,
                         'response_sha256':expected_response_digests,
                         'full_window_ns':list(map(str,full)),'narrow_window_ns':list(map(str,window)),
                         'open_tools_provenance':{'full':'measured','narrow':'measured' if window==full else 'unread'}})
    if failures:
        print('clip comparison rejected; see the private receipt')
        return 1
    print(f'clip sessions {sessions}, narrow slices {slices}, 0 differences')
    return 0


def main():
    parser = argparse.ArgumentParser(description='Independent exact time-split oracle')
    commands = parser.add_subparsers(dest='command',required=True)
    checking = commands.add_parser('check')
    checking.add_argument('--cases',default=os.path.join(DATA_DIR,'time-split-oracle-cases.json'))
    checking.add_argument('--mutate-expected',action='store_true')
    call_check = commands.add_parser('dispositions')
    for field in ('manifest-sha256','outcomes','dispositions','disposition-review'):
        call_check.add_argument('--'+field,required=True)
    for command,fields in (
        ('population',('manifest','membership','outcomes','dispositions','disposition-review','window-from','window-to','out')),
        ('compare',('manifest','membership','expected','actual','out')),
        ('clip',('manifest','membership','full','narrow','full-evidence','narrow-evidence','window-from','window-to','out')),
    ):
        sub = commands.add_parser(command)
        for field in (*fields,'manifest-sha256','membership-sha256'):
            sub.add_argument('--'+field,required=True)
    args = parser.parse_args()
    try:
        return globals()[args.command](args)
    except (KeyError,OSError,TypeError,ValueError) as exc:
        if hasattr(args,'out'):
            write_json(args.out+'.error.json',{'error':str(exc)})
            print(f'{args.command} rejected; see the private error receipt',file=sys.stderr)
        else:
            print(str(exc),file=sys.stderr)
        return 1
    finally:
        print(f"subprocess events: {AUDIT['subprocess']}, reader opens: {AUDIT['reader']}")


if __name__ == '__main__':
    sys.exit(main())
