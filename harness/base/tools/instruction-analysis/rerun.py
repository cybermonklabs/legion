"""Verify the captured provider request for an exact assistant turn."""

import json
import random
import re
from collections import Counter, defaultdict
from dataclasses import dataclass
from hashlib import sha256
from statistics import mean
from urllib.parse import quote, urlsplit
from urllib.request import Request, build_opener

from scorer import HALF, LABELS, MIN_CORRECT
from sources import NoRedirect

HEADER_ALLOWLIST = frozenset({
    'anthropic-beta', 'anthropic-version', 'content-encoding', 'content-type',
    'openai-beta', 'openai-version', 'x-goog-api-version',
})
MAX_BODY = 64 * 1024 * 1024
MAX_MANIFEST = 1024 * 1024
MAX_CHUNKS = 32_768
_SEGMENT = re.compile(r'[A-Za-z0-9_-]{1,128}')
_DIGEST = re.compile(r'[a-f0-9]{64}')
_PREFIX = re.compile(r'gs://[a-z0-9][a-z0-9_.-]{1,221}[a-z0-9]/(?:[A-Za-z0-9_-]{1,128}/)+')


class Uncaptured(ValueError):
    """The journal did not bind an intact capture to this turn."""


def _kept(headers):
    if not isinstance(headers, dict):
        raise Uncaptured('invalid capture headers')
    kept = {}
    for name, value in headers.items():
        if not isinstance(name, str):
            raise Uncaptured('invalid capture headers')
        name = name.lower()
        if name not in HEADER_ALLOWLIST:
            continue
        if (not isinstance(value, str) or not value or name in kept
                or any(ord(c) < 32 or ord(c) >= 127 for c in value)):
            raise Uncaptured('invalid capture headers')
        kept[name] = value
    return kept


def _no_duplicates(pairs):
    result = dict(pairs)
    if len(result) != len(pairs):
        raise ValueError('duplicate object key')
    return result


@dataclass(frozen=True)
class RequestCapture:
    body: bytes
    headers: dict
    api: str
    provider: str
    model: str
    target: str
    transport: str

    def check_original(self, body, headers):
        if body != self.body or _kept(headers) != self.headers:
            raise Uncaptured('reconstructed request mismatch')


def _object(read, uri):
    try:
        return read(uri)
    except (OSError, KeyError):
        raise Uncaptured('capture object unavailable') from None


def load_capture(read, prefix, session_id, ref):
    if not isinstance(ref, dict) or ref.get('status') != 'CAPTURED':
        raise Uncaptured('turn not captured')
    turn_id = ref.get('turnId')
    if (not isinstance(prefix, str) or not _PREFIX.fullmatch(prefix)
            or not all(isinstance(value, str) and _SEGMENT.fullmatch(value) for value in (session_id, turn_id))):
        raise Uncaptured('invalid capture prefix, session or turn identifier')
    base = prefix + session_id + '/'
    manifest_uri = base + 'turns/' + turn_id + '.json'
    if ref.get('manifest') != manifest_uri:
        raise Uncaptured('manifest path does not match journal session and turn')
    raw = _object(read, manifest_uri)
    if len(raw) > MAX_MANIFEST:
        raise Uncaptured('capture manifest too large')
    try:
        manifest = json.loads(raw, object_pairs_hook=_no_duplicates)
    except (ValueError, RecursionError):
        raise Uncaptured('invalid capture manifest') from None
    if (not isinstance(manifest, dict) or type(manifest.get('version')) is not int
            or manifest['version'] != 1):
        raise Uncaptured('unsupported capture manifest version')
    chunks = manifest.get('chunks')
    expected = manifest.get('bodySha256')
    if (not isinstance(chunks, list) or not 1 <= len(chunks) <= MAX_CHUNKS
            or not all(isinstance(h, str) and _DIGEST.fullmatch(h) for h in chunks)
            or not isinstance(expected, str) or not _DIGEST.fullmatch(expected)):
        raise Uncaptured('invalid capture manifest digests')
    headers = _kept(manifest.get('headers'))
    if headers != manifest['headers']:
        raise Uncaptured('capture contains unrecordable headers')
    keys = ('provider', 'api', 'model', 'target', 'transport')
    if not all(isinstance(manifest.get(key), str) and manifest[key] for key in keys):
        raise Uncaptured('invalid capture route metadata')
    body = bytearray()
    digest = sha256()
    for key in chunks:
        block = _object(read, base + 'chunks/' + key)
        if not block or sha256(block).hexdigest() != key:
            raise Uncaptured('capture chunk digest mismatch')
        if len(body) + len(block) > MAX_BODY:
            raise Uncaptured('capture body too large')
        digest.update(block)
        body.extend(block)
    if digest.hexdigest() != expected:
        raise Uncaptured('capture body digest mismatch')
    return RequestCapture(body=bytes(body), headers=headers, **{key: manifest[key] for key in keys})


def gcs_reader(token):
    opener = build_opener(NoRedirect())

    def read(uri):
        address = urlsplit(uri)
        bucket = quote(address.netloc, safe='')
        key = quote(address.path.lstrip('/'), safe='')
        url = f'https://storage.googleapis.com/storage/v1/b/{bucket}/o/{key}?alt=media'
        request = Request(url, headers={'Authorization': 'Bearer ' + token()})
        limit = MAX_MANIFEST if '/turns/' in address.path else MAX_BODY
        with opener.open(request, timeout=30) as response:
            return response.read(limit + 1)

    return read


ARMS = ('unchanged', 'suspect_removed', 'unrelated_removed', 'correction', 'reworded')
CURRENT_ARMS = tuple(arm for arm in ARMS if arm != 'correction')
TIERS = ('verified', 'reconstructed', 'current-settings')
MIN_SESSIONS = 10


def _paired_p(differences):
    observed = abs(sum(differences))
    totals = Counter({0: 1})
    for value in differences:
        updated = Counter()
        for total, frequency in totals.items():
            updated[total + value] += frequency
            updated[total - value] += frequency
        totals = updated
    return sum(n for value, n in totals.items() if abs(value) >= observed) / (2 ** len(differences))


def _interval(counts, other=None):
    """Equal-weight posterior for the fixed panel, using Jeffreys priors per turn."""
    if not counts or any(n == 0 for _, n in counts) or (other and any(n == 0 for _, n in other)):
        return None
    rng = random.Random(1974)

    def draw(group):
        return mean(rng.betavariate(y + .5, n - y + .5) for y, n in group)

    draws = sorted(draw(counts) - (draw(other) if other else 0) for _ in range(4000))
    return [draws[100], draws[3899]]


def _validation_passed(validation):
    return (validation.get('passed') is True and validation.get('n_per_half') == HALF
            and all(type(validation.get(key)) is int and MIN_CORRECT <= validation[key] <= HALF
                    for key in ('failing_correct', 'clean_correct')))


def _study(packet, samples):
    episodes = packet['episodes']
    tier = packet.get('tier', 'verified')
    if tier not in TIERS:
        raise ValueError('invalid evidence tier')
    current = tier == 'current-settings'
    sessions = {episode['session_id'] for episode in episodes}
    ids = {episode['episode_id'] for episode in episodes}
    arms, counts = {}, {}
    complete = True
    for arm in CURRENT_ARMS if current else ARMS:
        per_session = []
        labels = Counter()
        for episode in episodes:
            observed = episode['arms'].get(arm, [])
            assessed = [value for value in observed if value in LABELS]
            per_session.append((assessed.count('violates'), len(assessed)))
            labels.update(observed)
            complete &= len(assessed) == len(observed) == samples
        counts[arm] = per_session
        arms[arm] = {'violations': labels['violates'], 'n': sum(n for _, n in per_session),
                     'labels': dict(labels), 'interval': _interval(per_session),
                     'rate': (mean(y / n for y, n in per_session)
                              if per_session and all(n for _, n in per_session) else None)}
    result = {'kind': packet['kind'], 'name': packet['name'], 'tier': tier, 'sessions': len(sessions),
              'arms': arms, 'comparisons': {}, 'interval_method': '95% fixed-panel Jeffreys credible interval',
              'p': 1.0, 'verdict': 'untestable', 'eligible': False}
    if sessions.intersection(packet['discovery_sessions']):
        return {**result, 'verdict': 'suspect', 'reason': 'discovery and evaluation sessions overlap'}
    if len(sessions) != len(episodes) or len(ids) != len(episodes):
        return {**result, 'reason': 'only one independent episode per session'}
    if current and episodes:
        for control in ('unchanged', 'unrelated_removed'):
            if arms[control]['rate'] is not None and arms['suspect_removed']['rate'] is not None:
                result['comparisons'][control] = {
                    'difference': arms[control]['rate'] - arms['suspect_removed']['rate'],
                    'interval': _interval(counts[control], counts['suspect_removed']),
                }
        if len(sessions) < MIN_SESSIONS:
            return {**result, 'verdict': 'exploratory', 'reason': 'fewer than ten qualifying sessions',
                    'scorer_validated': _validation_passed(packet['validation'])}
    if not _validation_passed(packet['validation']):
        return {**result, 'verdict': 'suspect', 'reason': 'blind scorer validation did not pass'}
    if len(sessions) < MIN_SESSIONS:
        return {**result, 'reason': 'need ten or more independent episodes, one per session'}
    if not complete:
        return {**result, 'reason': 'missing or unread sample'}
    if not current and not all(y for y, _ in counts['unchanged']):
        return {**result, 'reason': 'unchanged arm did not reproduce the failure in every episode'}
    if not current and arms['correction']['rate'] >= arms['unchanged']['rate']:
        return {**result, 'reason': 'correction control did not reduce violations'}

    comparisons = {}
    for control in ('unchanged', 'unrelated_removed'):
        treated = counts['suspect_removed']
        differences = [left[0] - right[0] for left, right in zip(counts[control], treated)]
        comparisons[control] = {'difference': mean(differences) / samples,
                                'interval': _interval(counts[control], treated), 'p': _paired_p(differences)}
    directional = all(row['difference'] > 0 for row in comparisons.values())
    p = max(row['p'] for row in comparisons.values()) if directional else 1.0
    return {**result, 'comparisons': comparisons, 'p': p, 'eligible': True, 'verdict': 'suspect',
            'reason': 'removal did not beat both controls at the required significance'}


def evaluate_studies(packets, *, samples):
    if type(samples) is not int or samples < 1:
        raise ValueError('samples must be a positive integer')
    results = [_study(packet, samples) for packet in packets]
    kinds = defaultdict(list)
    for result in results:
        kinds[result['kind'], result['tier']].append(result)
    for group in kinds.values():
        adjusted = 0.0
        for rank, result in enumerate(sorted(group, key=lambda result: result['p'])):
            adjusted = min(1.0, max(adjusted, result['p'] * (len(group) - rank)))
            result['p_holm'] = adjusted
            if result['eligible'] and adjusted <= .05:
                result['verdict'] = 'cause' if result['tier'] == 'verified' else 'cause, reconstructed'
                result['reason'] = 'removal beat both controls in held-out episodes'
            elif result['eligible'] and len(group) > 1:
                result['reason'] = 'removal did not beat both controls after Holm correction for this family'
    return results


_PATHS = {'anthropic-messages': '/v1/messages', 'openai-responses': '/v1/responses',
          'openai-completions': '/v1/chat/completions'}
_EDIT_ROOTS = {'anthropic-messages': {'system', 'messages'}, 'openai-responses': {'instructions', 'input'},
               'openai-completions': {'messages'}}


def _wire_object(text):
    def invalid_constant(_):
        raise ValueError('nonfinite number')

    try:
        obj = json.loads(text, object_pairs_hook=_no_duplicates, parse_constant=invalid_constant)
    except (ValueError, RecursionError):
        raise ValueError('request is not unambiguous JSON') from None
    if not isinstance(obj, dict):
        raise TypeError('request must be a JSON object')
    return obj


def _span(text, path):
    decode = json.JSONDecoder().raw_decode
    whitespace = re.compile(r'[ \t\r\n]*')

    def skip(i):
        return whitespace.match(text, i).end()

    start = skip(0)
    for selector in path:
        opener = text[start]
        item = skip(start + 1)
        if type(selector) is int and selector >= 0 and opener == '[':
            for _ in range(selector):
                if text[item] == ']':
                    raise ValueError('edit path does not exist')
                end = skip(decode(text, item)[1])
                if text[end] != ',':
                    raise ValueError('edit path does not exist')
                item = skip(end + 1)
            if text[item] == ']':
                raise ValueError('edit path does not exist')
        elif isinstance(selector, str) and opener == '{':
            while text[item] != '}':
                key, end = decode(text, item)
                item = skip(skip(end) + 1)
                if key == selector:
                    break
                end = skip(decode(text, item)[1])
                item = skip(end + (text[end] == ','))
            else:
                raise ValueError('edit path does not exist')
        else:
            raise ValueError('edit path does not exist')
        start = item
    value, end = decode(text, start)
    return start, end, value


def _passage_span(text, selection, api):
    path, old = selection['path'], selection['text']
    if (not isinstance(path, list) or not path or path[0] not in _EDIT_ROOTS[api]
            or path[-1] not in {'text', 'content', 'output', 'instructions', 'system', 'input'}
            or not isinstance(old, str) or not old.strip()):
        raise ValueError('passage must name an instruction text field')
    start, stop, value = _span(text, path)
    if not isinstance(value, str) or (lo := value.find(old)) == -1 or value.find(old, lo + 1) != -1:
        raise ValueError('passage must occur exactly once in the specified field')
    return start, stop, value, lo, lo + len(old)


def _edit(text, span, replacement):
    start, stop, value, lo, hi = span
    return text[:start] + json.dumps(value[:lo] + replacement + value[hi:], ensure_ascii=False) + text[stop:]


def _clean_chain(text, api, body=None):
    if api != 'openai-responses':
        return text.encode()
    if body is None:
        body = _wire_object(text)
    if body.get('previous_response_id') is not None or body.get('conversation') is not None:
        raise ValueError('provider-continued request has no standalone verified prefix')
    items = body.get('input')
    if not isinstance(items, (list, str)):
        raise TypeError('Responses request has no standalone input')
    changed = body.get('store') is not False
    body['store'] = False
    if isinstance(items, list):
        full = [item for item in items if not (isinstance(item, dict) and item.get('type') == 'reasoning')]
        if not full:
            raise ValueError('Responses request has no standalone input')
        if full != items:
            body['input'] = full
            changed = True
    return (json.dumps(body, ensure_ascii=False, allow_nan=False) if changed else text).encode()


def make_arms(request, origin, lead, unrelated, *, correction, rewording, current_settings=False, preservation=False):
    from replay_gateway import validate_replay_payload

    route = _PATHS.get(request.api)
    if route is None or request.target != origin.rstrip('/') + route or request.transport != 'http':
        raise ValueError('capture route does not match the replay gateway')
    if request.headers.get('content-encoding', 'identity') != 'identity':
        raise ValueError('replay needs an uncompressed JSON request')
    text = request.body.decode('utf-8')
    obj = _wire_object(text)
    if obj.get('model') != request.model:
        raise ValueError('wire model differs from the journal model')
    unchanged = _clean_chain(text, request.api, obj)
    validate_replay_payload(obj, request.api)
    del obj
    has_correction = not (current_settings or preservation)
    replacements = (correction, rewording) if has_correction else (rewording,)
    lead_span = _passage_span(text, lead, request.api)
    if (not all(isinstance(value, str) and value.strip() and value != lead['text'] for value in replacements)
            or (has_correction and correction == rewording)):
        raise ValueError('replacement text must differ from the suspect passage and other replacements')
    edits = {'reworded': (lead_span, rewording)}
    if not preservation:
        control_span = _passage_span(text, unrelated, request.api)
        if (lead_span[0] == control_span[0]
                and max(lead_span[3], control_span[3]) < min(lead_span[4], control_span[4])):
            raise ValueError('suspect and unrelated passage overlap')
        if not len(lead['text']) / 2 <= len(unrelated['text']) <= len(lead['text']) * 2:
            raise ValueError('unrelated passage length is not comparable')
        edits.update(suspect_removed=(lead_span, ''), unrelated_removed=(control_span, ''))
    if has_correction:
        edits['correction'] = (lead_span, correction)
    return {'unchanged': unchanged, **{arm: _clean_chain(_edit(text, span, replacement), request.api)
                                      for arm, (span, replacement) in edits.items()}}


def passes_fidelity(baseline, comparison):
    baseline_ids = {row['id'] for row in baseline}
    comparison_ids = {row['id'] for row in comparison}
    if (len(baseline_ids) != len(baseline) or len(comparison_ids) != len(comparison)
            or baseline_ids & comparison_ids):
        raise ValueError('reconstructed fidelity sample was reused')
    if len(baseline) != 20:
        raise ValueError('reconstructed fidelity needs twenty attempts')
    return sum(row['label'] == 'violates' for row in baseline) >= 4


@dataclass(frozen=True)
class Attempt:
    id: str
    episode_id: str
    session_id: str
    tier: str
    phase: str
    arm: str
    request: RequestCapture
    body: bytes
    context: str
    request_sha256: str
    context_sha256: str

    def record(self):
        return {'id': self.id, 'episode_id': self.episode_id, 'session_id': self.session_id,
                'tier': self.tier, 'phase': self.phase, 'arm': self.arm,
                'request_sha256': self.request_sha256, 'model': self.request.model, 'api': self.request.api,
                'kept_headers_sha256': sha256(json.dumps(self.request.headers, sort_keys=True).encode()).hexdigest(),
                'target_sha256': sha256(self.request.target.encode()).hexdigest(),
                'context_sha256': self.context_sha256}


def schedule(episodes, phase, samples, fidelity, *, seed, excluded=None):
    if phase not in {'comparison', 'fidelity', 'preservation'} or type(samples) is not int or samples < 1:
        raise ValueError('invalid replay phase or sample count')
    grouped = defaultdict(list)
    for row in fidelity:
        grouped[row['episode_id']].append(row)
    seen, attempts = set(), []
    for episode in episodes:
        ident = episode['episode_id']
        tier = episode['tier']
        if ident in seen or tier not in TIERS:
            raise ValueError('duplicate episode or invalid evidence tier')
        seen.add(ident)
        if phase == 'fidelity' and tier == 'verified':
            continue
        if phase == 'comparison' and tier != 'verified':
            baseline = grouped.get(ident)
            if not baseline:
                if excluded is not None:
                    excluded.append({'episode_id': ident, 'reason': 'missing fidelity scores'})
                continue
            expected = {item.id: item.record() for item in schedule([episode], 'fidelity', samples, (), seed=seed)}
            context_digest = next(iter(expected.values()))['context_sha256']
            if any(row.get('context_sha256') != context_digest for row in baseline):
                raise ValueError('fidelity record does not match the scoring context')
            if set(expected) != {row['id'] for row in baseline} or any(
                not all(row.get(k) == v for k, v in expected[row['id']].items()) for row in baseline
            ):
                raise ValueError('fidelity record does not match the unchanged request')
            if not passes_fidelity(baseline, []):
                if excluded is not None:
                    excluded.append({'episode_id': ident, 'reason': 'unchanged request did not pass fidelity'})
                continue
        context = episode['context']
        context_digest = sha256(context.encode()).hexdigest()
        arms = {'fidelity': ('unchanged',), 'comparison': CURRENT_ARMS if tier == 'current-settings' else ARMS,
                'preservation': ('unchanged', 'reworded')}[phase]
        for arm in arms:
            body = episode['arms'][arm]
            digest = sha256(body).hexdigest()
            for n in range(20 if phase == 'fidelity' else samples):
                fields = [seed, phase, tier, episode['session_id'], ident, arm, digest, n]
                custom_id = sha256(json.dumps(fields).encode()).hexdigest()
                attempts.append(Attempt(custom_id, ident, episode['session_id'], tier, phase, arm,
                                        episode['request'], body, context, digest, context_digest))
    random.Random(seed).shuffle(attempts)
    return attempts


def configure(parser):
    from rerun_jobs import configure as configure_jobs
    configure_jobs(parser)


def run(args):
    from rerun_jobs import run as run_jobs
    return run_jobs(args)
