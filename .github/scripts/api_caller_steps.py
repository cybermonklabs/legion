"""Rule 20 of check-workflow-files.sh: the API caller census and its recorder routes.

The census lists workflow steps, including calls reached through local composite actions.
Step selectors use an id, then a uses value, then a name, then the first run line; a uses
value and a run line carry an occurrence suffix. Inserting the recorder does not change them.
Discovery starts from token grants and the pinned actions' token defaults, never API URLs.
Shell reachability uses rule 6's runs_any and helper_reachers, including its COMMAND_PLACE
forms. Only hosted e2e entry points join that graph; test scripts and test libraries do not.
The gh-read implementation is the trusted recording bridge, not another caller to wrap.
A bare gh is a command that shell_commands.py, the lexer check-release-credentials.sh reads
commands with, finds in command position (behind eval, an interpreter's -c string or a
$(...) too, never in quoted text). gh alone and gh --version send no request.
The release bridge's exact gh dispatch block is trusted only for its own final exec
fallback; every other raw gh in release-push.sh or a reached script remains in scope.
The exact api-record-open step hashes only its GH_TOKEN; other grants in that step
and token-default actions still need rows.

This is a source check, not a shell interpreter: dynamically generated commands and runtime
HTTP behavior still need the proof route each row names. The isolated listener's inline route
is checked for its request function, body-free header reads and terminal contract fields;
its real-run proof, not this source check, establishes that the observations match requests.
GitHub prints each step's run text in the job log, and the reading takes the first record marker
on a log line for a record, so a recorded job's run texts must not hold a literal one (case g).

is_recorder matches every api-record action step, whatever its mode; is_recording, only one whose
with.mode is absent or the literal record. Only a recording invocation needs no row of its own and
counts as the action route's one recorder, so a check-upload invocation is never evidence that
recording is active, and the release and listener routes still refuse every api-record step. A
check-upload invocation needs its own client: none, recorder: none row with CHECK_ROUTE, and the
step right after it must be the pinned upload-artifact of its exact upload-path and artifact-name,
whose if: requires that check's success (requires_success); any other mode is refused (case h).
"""
import json
import re
from collections import Counter
from pathlib import Path

import yaml
from bun_test_steps import first_line
from ci_router_outputs import Refused, expression_of, tokens
from shell_commands import command_lines
from workflow_paths import mapping_get, scalar

CENSUS = Path('.github/api-callers.yaml')
RECORDER_ACTION = Path('.github/actions/api-record/action.yml')
FORWARD_ROUTES = Path('.github/actions/api-record/forward-routes.json')
FIXED_LISTEN = re.compile(r'127\.0\.0\.1:([0-9]{1,5})')
TOKEN = re.compile(r"github\s*(?:\.\s*token|\[\s*['\"]token['\"]\s*\])|secrets\s*(?:\.\s*GITHUB_TOKEN|\[\s*['\"]GITHUB_TOKEN['\"]\s*\])", re.I)
DEFAULT_ACTIONS = {
    'actions/checkout', 'actions/setup-go', 'actions/setup-node', 'oven-sh/setup-bun',
    'docker/build-push-action', 'docker/setup-buildx-action',
    'actions/attest-build-provenance', 'actions/attest', 'actions/configure-pages',
    'actions/deploy-pages', 'actions/download-artifact',
    'github/codeql-action/init', 'github/codeql-action/analyze', 'github/codeql-action/upload-sarif',
}
# The workflows rule 1 of check-release-credentials.sh reads for credentialed jobs: the three release
# workflows and dispatch-grant-backfill.yaml, which puts a file on releases already published.
RELEASES = {'release.yaml', 'release-envoy-listener.yaml', 'release-envoy-infra.yaml', 'dispatch-grant-backfill.yaml'}
# Rule 1 of check-release-credentials.sh, as that check spells it (WRITE_SCOPES, DEPLOY_KEY_REF
# and write_scopes there): a write scope of the job's own permissions, or the workflow's where the
# job has none, or the deploy key named by dot or by index in any key or string of the job or of
# the workflow's env.
WRITE_SCOPES = ('contents', 'id-token', 'attestations', 'actions', 'packages')
DEPLOY_KEY_REF = re.compile(r"secrets\s*(\.\s*DEPLOY_KEY\b|\[\s*['\"]DEPLOY_KEY['\"]\s*\])", re.IGNORECASE)
RELEASE_PUSH = '"$GITHUB_WORKSPACE/.github/scripts/release-push.sh"'
MATRIX = '${{ toJSON(matrix) }}'
# The route of a check-upload invocation's row: the action runs the reader's --check-upload once.
CHECK_ROUTE = 'one local python3 checker subprocess; no network request'
# The upload a check-upload invocation guards, pinned as rule 19 (j) of ci_workflow_rules.py pins one.
UPLOAD_USES = re.compile(r'actions/upload-artifact@[0-9a-f]{40}')
# The record markers the reading reads a log line by.
RECORD_MARKERS = ('api-record: ', 'api-inline: ')
# A checkout ref read from env, which own_checkout resolves through the step's, job's and workflow's env.
ENV_REF = re.compile(r'\$\{\{\s*env\.([A-Za-z_][A-Za-z0-9_]*)\s*\}\}')
CLIENTS = {'gh', 'curl', 'node', 'go', 'mise', 'none'}
# The jobs that check a pull request's head out first and the run's own commit after it, under
# the condition of their ci-ok report: their recorder follows that checkout, with its condition.
HEAD_FIRST = {('.github/workflows/ci-image-build.yaml', job) for job in ('prepare', 'build', 'publish')}
# These non-release image attest jobs use the same approved trusted helper open/close route.
HELPER_JOBS = {('.github/workflows/ci-image-build.yaml', 'attest'), ('.github/workflows/worker-image.yaml', 'attest')}
# A named, temporary exception, not a directory-wide exception for proof workflows.
PROOF_EXCLUSION = {
    'name': 'temporary-api-record-proofs',
    'workflows': ['.github/workflows/api-record-proof.yaml', '.github/workflows/api-record-container-probe.yaml'],
    'scripts': ['.github/scripts/api-record-proof*', '.github/actions/api-record-proof-composite/action.yml',
                'tools/quality/cmd/apirecord-proof/main.go'],
}


def scope(env):
    """An env block as a mapping; an env written as one expression names no variable here."""
    return env if isinstance(env, dict) else {}


def selectors(steps):
    """Stable workflow step keys, shared by coverage checks and census maintenance."""
    counts = Counter()
    for step in steps:
        if step.get('id'):
            yield 'id:' + str(step['id'])
            continue
        uses = str(step.get('uses', '')).split('@')[0]
        if uses:
            base = 'uses:' + uses
        elif step.get('name'):
            yield 'name:' + str(step['name'])
            continue
        else:
            lines = [line.strip() for line in str(step.get('run', '')).splitlines()
                     if line.strip() and not line.lstrip().startswith('#')]
            base = 'run:' + (lines[0] if lines else '')
        counts[base] += 1
        yield f'{base}#{counts[base]}'


def texts_of(node):
    """Every key and every string value under node, as check-release-credentials.sh's texts_of reads them."""
    if isinstance(node, dict):
        for key, value in node.items():
            yield str(key)
            yield from texts_of(value)
    elif isinstance(node, list):
        for item in node:
            yield from texts_of(item)
    elif isinstance(node, str):
        yield node


def is_credentialed(path, document, job):
    """Rule 1 of check-release-credentials.sh, for that check's release workflows."""
    if path.name not in RELEASES:
        return False
    permissions = job['permissions'] if 'permissions' in job else document.get('permissions')
    writes = permissions == 'write-all' or (
        isinstance(permissions, dict) and any(permissions.get(scope) == 'write' for scope in WRITE_SCOPES))
    return writes or any(DEPLOY_KEY_REF.search(text) for text in [*texts_of(job), *texts_of(document.get('env'))])


def raw_gh(text):
    """The lines of each command-position gh that can send a request (the module's head)."""
    for number, words in command_lines(text):
        if words[0] == 'command' and len(words) > 1 and not words[1].startswith('-'):
            words = words[1:]
        if words[0] == 'gh' and len(words) > 1 and words[1] != '--version':
            yield number


RELEASE_GH_BRIDGE = re.compile(
    r'^  gh\)\n'
    r'    shift\n'
    r'    if \[ -n "\$\{RUNNER_TEMP:-\}" \] && \[ -x "\$RUNNER_TEMP/api-record/bin/gh" \]; then\n'
    r'      exec "\$RUNNER_TEMP/api-record/bin/gh" "\$@"\n'
    r'    fi\n'
    r'    (?P<fallback>exec gh "\$@")\n'
    r'    ;;\n', re.M)


class Reachability:
    def __init__(self, runs_any, reachers):
        self.runs_any = runs_any
        self.helper_scripts, self.helper_actions = reachers
        self.scripts = {}
        for path in Path('.github/scripts').glob('*.sh'):
            if not path.name.endswith('.test.sh') and 'test-lib' not in path.name:
                self.scripts[path.name] = path
        inventory = Path('.github/e2e-scripts.json')
        self.hosted = set()
        if inventory.is_file():
            self.hosted = {row['script'] for row in json.loads(inventory.read_text()).get('hosted', [])}
            for name in self.hosted:
                path = Path('scripts/e2e') / name
                if path.is_file():
                    self.scripts[name] = path
        self.texts = {name: path.read_text() for name, path in self.scripts.items()}
        release = self.texts.get('release-push.sh', '')
        bridge = RELEASE_GH_BRIDGE.search(release)
        self.release_gh_fallback = release.count('\n', 0, bridge.start('fallback')) + 1 if bridge else None
        self.edges = {name: runs_any(text, {n for n in self.scripts if n in text})
                      for name, text in self.texts.items()}
        self.actions = {}
        self.path_cache = {}
        # Each reached script's bare gh lines, lexed once however many steps reach it.
        self.raw_lines = {}

    def script_paths(self, text):
        if text in self.path_cache:
            yield from self.path_cache[text]
            return
        pending = self.runs_any(text, {name for name in self.scripts if name in text})
        # e2e.yaml runs the hosted entry selected by its matrix through SCRIPT.
        if 'scripts/e2e/$SCRIPT' in text or ('scripts/e2e/' in text and '${{ matrix.' in text):
            pending.extend(self.hosted)
        seen = set()
        while pending:
            name = pending.pop()
            if name in seen or name not in self.scripts:
                continue
            seen.add(name)
            yield self.scripts[name]
            pending.extend(self.edges[name])
        self.path_cache[text] = tuple(self.scripts[name] for name in sorted(seen))

    def sources(self, step, path, seen=frozenset()):
        """The step and every composite step it runs; paths retain evidence line numbers."""
        yield path, step
        uses = str(step.get('uses', ''))
        match = re.search(r'(?:^\./|/)\.github/actions/(.+?)/?$', uses)
        if not match or match[1] in seen or match[1] == 'api-record':
            return
        name = match[1]
        if name not in self.actions:
            action = next((p for p in (Path('.github/actions') / name).glob('action.y*ml')), None)
            # An action file that does not parse is rule 11's refusal, with its line; here it
            # holds no step.
            try:
                document = yaml.safe_load(action.read_text()) if action else {}
            except (OSError, UnicodeDecodeError, yaml.YAMLError):
                document = {}
            runs = document.get('runs') if isinstance(document, dict) else None
            steps = runs.get('steps') if isinstance(runs, dict) else None
            self.actions[name] = (action, steps if isinstance(steps, list) else [])
        action, steps = self.actions[name]
        for child in steps:
            if isinstance(child, dict):
                yield from self.sources(child, action, seen | {name})

    def needs_row(self, step, path):
        for _, source in self.sources(step, path):
            action = str(source.get('uses', '')).split('@')[0].lower()
            if str(source.get('run', '')).strip() == RELEASE_PUSH + ' api-record-open':
                env = source.get('env') or {}
                if env.get('GH_TOKEN') == '${{ github.token }}':
                    source = {**source, 'env': {key: value for key, value in env.items() if key != 'GH_TOKEN'}}
            if TOKEN.search(str(source)) or action in DEFAULT_ACTIONS:
                return True
        return False

    def reaches_bridge(self, step):
        run = str(step.get('run', ''))
        if self.runs_any(run, {name for name in self.helper_scripts if name in run}):
            return True
        local = re.search(r'(?:^\./|/)\.github/actions/([^/]+)/?$', str(step.get('uses', '')))
        return bool(local and local[1] in self.helper_actions) or bool(
            re.search(r'\b(?:gh_read|gh_wait_reset)\s|api-record/bin/gh|release-push\.sh[\"\x27]?\s+gh\b', run))

    def bare_calls(self, step, path):
        for source_path, source in self.sources(step, path):
            text = str(source.get('run', ''))
            for line in raw_gh(text):
                yield source_path, line
            for script in self.script_paths(text):
                if script.name == 'gh-read.sh':
                    continue
                if script.name not in self.raw_lines:
                    self.raw_lines[script.name] = list(raw_gh(self.texts[script.name]))
                for line in self.raw_lines[script.name]:
                    if script == Path('.github/scripts/release-push.sh') and line == self.release_gh_fallback:
                        continue
                    yield script, line


class ApiCallerCheck:
    def __init__(self, problem, runs_any, reachers):
        self.problem = problem
        self.reach = Reachability(runs_any, reachers)
        self.rows = {}
        self.seen = set()
        self.refused_jobs = set()
        self.exclusions = set()
        # The recorded jobs and their API caller rows, for the pass line.
        self.recorded = set()
        self.callers = 0
        if not CENSUS.is_file():
            if RECORDER_ACTION.is_file():
                problem(CENSUS, f'API census (c): {CENSUS} is required when {RECORDER_ACTION} exists.', line=1)
            return
        try:
            doc = yaml.safe_load(CENSUS.read_text())
            if not isinstance(doc, dict) or doc.get('version') != 1 or not isinstance(doc.get('callers'), list):
                raise ValueError('expected version: 1 and a callers list')
            for exclusion in doc.get('exclusions', []):
                if exclusion != PROOF_EXCLUSION:
                    raise ValueError(f'only the named {PROOF_EXCLUSION["name"]} exclusion is allowed')
                self.exclusions.update(PROOF_EXCLUSION['workflows'])
            required = {'workflow', 'job', 'step', 'client', 'recorder', 'route', 'events',
                        'budget_owner_kind', 'proof_route', 'evidence'}
            for row in doc['callers']:
                if not isinstance(row, dict) or required - row.keys():
                    raise ValueError('every caller needs ' + ', '.join(sorted(required)))
                if row['client'] not in CLIENTS:
                    raise ValueError('a caller uses a known client')
                if row['budget_owner_kind'] not in {'actions_repository', 'unknown'}:
                    raise ValueError('budget_owner_kind must be actions_repository or unknown')
                if row['budget_owner_kind'] == 'unknown' and row.get('budget_owner_label') != 'anonymous':
                    raise ValueError('unknown budget ownership needs budget_owner_label: anonymous')
                if not row['events'] or not row['proof_route'] or not row['evidence'] or not row['route']:
                    raise ValueError('events, proof_route, evidence and route must not be empty')
                if row['recorder'] not in {'action', 'release-push', 'inline', 'none'}:
                    raise ValueError('recorder must be action, release-push, inline or none')
                if (row['client'] == 'none') != (row['recorder'] == 'none'):
                    raise ValueError('only client: none uses recorder: none')
                key = (row['workflow'], str(row['job']), row['step'])
                self.rows.setdefault(key, []).append(row)
        except (OSError, ValueError, TypeError, yaml.YAMLError) as error:
            problem(CENSUS, f'{CENSUS}: API census (c): {error}', line=1)

    def refuse(self, path, job, index, step, message, case, line=None):
        line = line or step.start_mark.line + 1
        name = scalar(mapping_get(step, 'name')) or scalar(mapping_get(step, 'id')) or ''
        self.refused_jobs.add((str(path), job))
        self.problem(path, f'{path}:{line}: job {job}, step {index}' + (f' ({name})' if name else '')
                     + f': API census ({case}): {message}', line=line)

    def check(self, path, root, document):
        # Other-rule fixtures have neither the action nor the census. A missing census in a
        # recorder tree is already refused by __init__, rather than silently disabling the rule.
        if str(path) in self.exclusions or not CENSUS.is_file():
            return
        jobs_node = mapping_get(root, 'jobs')
        if not isinstance(document, dict) or not isinstance(jobs_node, yaml.MappingNode):
            return
        for job_key, job_node in jobs_node.value:
            job_id = scalar(job_key)
            job = document.get('jobs', {}).get(job_id, {})
            steps_node = mapping_get(job_node, 'steps')
            if not isinstance(job, dict) or not isinstance(steps_node, yaml.SequenceNode):
                continue
            steps = job.get('steps', [])
            keys = list(selectors(steps))
            rows_by_index = {}
            inherited = str(document.get('env', {})) + str(job.get('env', {}))
            env = {**scope(document.get('env')), **scope(job.get('env'))}
            for index, (step, node, key) in enumerate(zip(steps, steps_node.value, keys)):
                identity = (str(path), job_id, key)
                self.seen.add(identity)
                rows = self.rows.get(identity, [])
                rows_by_index[index] = rows
                if not rows and self.reach.needs_row(step, path) and not self.is_recording(step):
                    self.refuse(path, job_id, index + 1, node, f'{key} grants a GitHub token or runs an action with a token default, but has no row in {CENSUS}.', 'c')
                bare = list(self.reach.bare_calls(step, path))
                inline = path.name == 'image-candidate.yaml' and job_id == 'listener'
                if bare and not inline:
                    source, line = bare[0]
                    if source == path:
                        line += first_line(mapping_get(node, 'run')) - 1
                    location = (f'{source}, run-body line {line}' if source.suffix in {'.yml', '.yaml'} and source != path
                                else f'{source}:{line}')
                    self.refuse(path, job_id, index + 1, node,
                                f'bare gh at {location}; use gh_read, gh_wait_reset or $RUNNER_TEMP/api-record/bin/gh'
                                + (f'; this credentialed job must use {RELEASE_PUSH} gh in run bodies.'
                                   if is_credentialed(path, document, job) else '.'), 'c')
                if is_credentialed(path, document, job) and re.search(r'api-record/bin/gh|\b(?:gh_read|gh_wait_reset)\s', str(step.get('run', ''))):
                    self.refuse(path, job_id, index + 1, node, f'this credentialed job must call gh through {RELEASE_PUSH} gh.', 'c')
            self.check_uploads(path, job_id, steps, steps_node, rows_by_index)
            active = [(index, row) for index, rows in rows_by_index.items() for row in rows if row['client'] != 'none']
            listed = [index for index, rows in rows_by_index.items() if rows]
            if TOKEN.search(inherited) and not listed:
                self.refuse(path, job_id, 1, steps_node.value[0], f'the inherited GitHub token grant has no row in {CENSUS}.', 'c')
            if not listed:
                continue
            first = active[0][0] if active else listed[0]
            refuse = lambda index, message, case: self.refuse(path, job_id, index + 1, steps_node.value[index], message, case)
            if not active:
                continue
            self.recorded.add((str(path), job_id))
            self.callers += len(active)
            self.check_markers(path, job_id, steps, steps_node)
            helper = is_credentialed(path, document, job) or (str(path), job_id) in HELPER_JOBS
            expected_route = ('inline' if path.name == 'image-candidate.yaml' and job_id == 'listener'
                              else 'release-push' if helper else 'action')
            for index, row in active:
                if row['recorder'] != expected_route:
                    refuse(index, f'the census recorder route must be {expected_route} for this job class.', 'c')
                if row['client'] == 'gh' and expected_route != 'inline' and not self.reach.reaches_bridge(steps[index]):
                    run = str(steps[index].get('run', '')).strip()
                    if run != 'gh --version':
                        refuse(index, 'the gh caller reaches no gh-read.sh bridge or approved recorder wrapper.', 'c')
                if row['client'] == 'mise':
                    self.check_forwarder_routes(row, lambda message, index=index: refuse(index, message, 'g'))
                    if path.name in {'ci-job-tool-fallback.yaml', 'ci-job-tool-fallback-arm.yaml'}:
                        address = FIXED_LISTEN.fullmatch(str(env.get('API_RECORD_FORWARD_LISTEN', '')))
                        if address is None or not 1 <= int(address[1]) <= 65535:
                            refuse(index, 'a native tool-fallback mise caller needs API_RECORD_FORWARD_LISTEN '
                                   'in the job env, a fixed 127.0.0.1:<port> from 1 to 65535.', 'g')
            if path.name == 'image-candidate.yaml' and job_id == 'listener':
                self.check_inline(job, steps, refuse, first)
                continue
            if helper:
                self.check_release(path, steps, refuse, first)
                own = next((s for s in steps if self.own_checkout(s, env)), {})
                self.check_node_steps(job, steps, active, str((own.get('with') or {}).get('path', '')).strip('/'), refuse)
                continue
            recorders = [index for index, step in enumerate(steps) if self.is_recording(step)]
            if len(recorders) != 1:
                refuse(first, 'the action route needs exactly one recording api-record step (with no mode, or mode: record) immediately after its own-commit checkout, or the two-build jobs\' exact checkout-recovery sequence.', 'a')
                continue
            recorder = recorders[0]
            own = [(i, s) for i, s in enumerate(steps) if self.own_checkout(s, env)]
            expected = self.recorder_after_checkout(path, job_id, steps, own)
            step = steps[recorder]
            checkout = own[0][1] if own else {}
            checkout_path = str((checkout.get('with') or {}).get('path', '')).strip('/')
            action_path = './' + (checkout_path + '/' if checkout_path else '') + '.github/actions/api-record'
            # Only the image build's jobs, which check a pull request's head out first, copy their
            # own-commit checkout's condition. Other action jobs open even on zero-call legs, so
            # neither checkout nor recorder may be guarded.
            image = (str(path), job_id) in HEAD_FIRST
            condition_ok = (step.get('if') == checkout.get('if') if image else 'if' not in step and 'if' not in checkout)
            inputs = step.get('with') or {}
            if (recorder != expected or str(step.get('uses')) != action_path
                    or inputs.get('matrix') != MATRIX or inputs.get('job-workflow') != str(path)
                    or 'continue-on-error' in step or not condition_ok):
                refuse(recorder, f'use {action_path} immediately after the first own-commit checkout that contains it (after the exact recovery sequence in the two two-build jobs), with matrix: {MATRIX}, literal job-workflow: {path}, no continue-on-error and no if on the checkout or recorder (only ci-image-build.yaml\'s jobs copy their checkout if).', 'a')
            self.check_node_steps(job, steps, active, checkout_path, refuse)
            for index, row in active:
                if index <= recorder:
                    refuse(index, 'the API caller precedes the recorder.', 'a')

    @staticmethod
    def recorder_after_checkout(path, job_id, steps, own):
        """Only the two named jobs may finish their exact checkout recovery before opening."""
        if str(path) != '.github/workflows/ci-job-dispatch-two-builds.yaml' or job_id not in {
                'dispatch-two-builds', 'dispatch-two-builds-same'}:
            return own[0][0] + 1 if own else None
        if not own or own[0][0] != 0 or len(steps) < 3:
            return None
        checkout, cleanup, retry = steps[:3]
        uses = checkout.get('uses')
        condition = "steps.checkout.outcome != 'success'"
        cleanup_run = (
            'pgrep -a git || true\n'
            'pkill -KILL -x git || true\n'
            'pkill -KILL -f git-remote-http || true\n'
            'while pgrep -x git > /dev/null || pgrep -f git-remote-http > /dev/null; do sleep 1; done\n'
            'pgrep -a git || echo "no git process is left"\n'
            'find "$GITHUB_WORKSPACE" -mindepth 1 -delete\n'
        )
        if (checkout != {
                'id': 'checkout', 'uses': uses, 'timeout-minutes': 2,
                'continue-on-error': True, 'with': {'persist-credentials': False}}
                or cleanup != {
                    'name': 'End the git processes and the workspace a first attempt cut at its budget leaves',
                    'if': condition, 'timeout-minutes': 2, 'run': cleanup_run}
                or retry != {
                    'name': 'Check out again, after a first attempt that did not complete',
                    'if': condition, 'uses': uses, 'timeout-minutes': 2,
                    'with': {'persist-credentials': False}}):
            return None
        return 3

    @staticmethod
    def check_node_steps(job, steps, active, checkout_path, refuse):
        for index, row in active:
            if row['client'] != 'node' or 'uses' not in steps[index]:
                continue
            preload = '--require=${{ github.workspace }}/' + (checkout_path + '/' if checkout_path else '') + '.github/actions/api-record/preload.cjs'
            if job.get('container'):
                preload = row.get('container_preload', '')
                if '${{ github.workspace }}' in preload:
                    preload = ''
            options = str((steps[index].get('env') or {}).get('NODE_OPTIONS', ''))
            if not preload or preload not in options:
                refuse(index, 'the Node caller needs its own env.NODE_OPTIONS containing ' + (preload or 'a census-named container preload path') + '.', 'b')
            if str(steps[index].get('uses', '')).startswith('actions/attest-build-provenance@'):
                refuse(index, 'attest-build-provenance replaces NODE_OPTIONS; use its pinned actions/attest step and keep --max-http-header-size=32768.', 'b')
            elif str(steps[index].get('uses', '')).startswith('actions/attest@') and '--max-http-header-size=32768' not in options:
                refuse(index, 'actions/attest must retain --max-http-header-size=32768 beside the preload.', 'b')

    @staticmethod
    def is_recorder(step):
        return bool(re.search(r'(?:^|/)\.github/actions/api-record/?$', str(step.get('uses', ''))))

    @staticmethod
    def mode(step):
        """An api-record step's with.mode, where an absent one is record."""
        return (step.get('with') or {}).get('mode', 'record')

    @classmethod
    def is_recording(cls, step):
        return cls.is_recorder(step) and cls.mode(step) == 'record'

    @staticmethod
    def requires_success(condition, step_id):
        """Whether an if: requires steps.<step_id>.outcome == 'success': that comparison, written so, is one
        term of the condition's top-level && chain, and no || stands at that level. A term under ! or in
        parentheses, or beside a top-level ||, requires nothing. It reads the forms written here with the
        router's tokenizer and evaluates nothing; any other form is no requirement."""
        if not isinstance(condition, str):
            return False
        text = condition.strip()
        expression = expression_of(text)
        try:
            items = tokens(expression if expression is not None else text)
        except Refused:
            return False
        terms, term, depth = [], [], 0
        for kind, value in items:
            depth += (value == '(') - (value == ')')
            if depth < 0 or (depth == 0 and value == '||'):
                return False
            if depth == 0 and value == '&&':
                terms.append(term)
                term = []
            else:
                term.append((kind, value))
        terms.append(term)
        return depth == 0 and [('name', f'steps.{step_id}.outcome'), ('op', '=='), ('string', "'success'")] in terms

    def check_uploads(self, path, job_id, steps, steps_node, rows_by_index):
        """Case h, in every job: each check-upload invocation's own row, and its upload right after it."""
        for index, step in enumerate(steps):
            if not self.is_recorder(step):
                continue
            mode = self.mode(step)
            if mode == 'record':
                continue
            refuse = lambda message, case='h': self.refuse(path, job_id, index + 1, steps_node.value[index], message, case)
            if mode != 'check-upload':
                refuse(f'unknown api-record mode {mode!r}: a step records with no mode or mode: record, or checks with mode: check-upload.')
                continue
            rows = rows_by_index[index]
            row_message = (f'a check-upload invocation needs its own row in {CENSUS}: client: none, recorder: none '
                           f'and route: {CHECK_ROUTE}.')
            if not rows:
                if not self.reach.needs_row(step, path):   # otherwise case c already names the missing row
                    refuse(row_message, 'c')
            elif len(rows) != 1 or (rows[0]['client'], rows[0]['recorder'], rows[0]['route']) != ('none', 'none', CHECK_ROUTE):
                refuse(row_message)
            upload = steps[index + 1] if index + 1 < len(steps) else {}
            if not UPLOAD_USES.fullmatch(str(upload.get('uses', ''))):
                refuse('the step right after a check-upload invocation must be its upload, actions/upload-artifact '
                       'pinned by a full commit SHA, with no step between them.')
                continue
            inputs, given = step.get('with') or {}, upload.get('with') or {}
            if (not inputs.get('upload-path') or inputs.get('upload-path') != given.get('path')
                    or not inputs.get('artifact-name') or inputs.get('artifact-name') != given.get('name')):
                refuse("upload-path and artifact-name must be the next upload's path and name, written exactly as it writes them.")
            if not step.get('id') or not self.requires_success(upload.get('if'), step['id']):
                refuse("the next upload's if: must require steps.<this check's id>.outcome == 'success' as a term of "
                       "its top-level && chain, with no || and no ! around it; always() may stand beside it.")

    @staticmethod
    def own_checkout(step, env=None):
        if not str(step.get('uses', '')).lower().startswith('actions/checkout@'):
            return False
        inputs = step.get('with') or {}
        ref = inputs.get('ref', '${{ github.sha }}')
        # worker-image.yaml's build checks out ${{ env.BUILT_SHA }}, which its job sets to ${{ github.sha }}.
        named = ENV_REF.fullmatch(str(ref).strip())
        if named:
            ref = {**(env or {}), **scope(step.get('env'))}.get(named.group(1), ref)
        if ref != '${{ github.sha }}' or inputs.get('repository', '${{ github.repository }}') != '${{ github.repository }}':
            return False
        sparse = str(inputs.get('sparse-checkout', '')).strip()
        if not sparse:
            return True
        paths = [part.strip().strip('/') for part in sparse.splitlines()]
        return any(part in {'.github', '.github/actions', '.github/actions/api-record'} for part in paths)

    def check_release(self, path, steps, refuse, first):
        checkouts = [i for i, s in enumerate(steps) if str(s.get('uses', '')).startswith('actions/checkout@')]
        opens = [i for i, s in enumerate(steps) if str(s.get('run', '')).strip() == RELEASE_PUSH + ' api-record-open']
        closes = [i for i, s in enumerate(steps) if str(s.get('run', '')).strip() == RELEASE_PUSH + ' api-record-close']
        if any(self.is_recorder(s) for s in steps) or len(opens) != 1 or len(closes) != 1 or not checkouts:
            refuse(first, f'the credentialed release route needs {RELEASE_PUSH} api-record-open after checkout and api-record-close last, and no recorder action.', 'e')
            return
        opening, closing = opens[0], closes[0]
        env = steps[opening].get('env') or {}
        if (opening != checkouts[0] + 1 or 'if' in steps[opening] or 'continue-on-error' in steps[opening]
                or env.get('GH_TOKEN') != '${{ github.token }}' or env.get('API_RECORD_MATRIX') != MATRIX
                or env.get('API_RECORD_JOB_WORKFLOW') != str(path)):
            refuse(opening, f'api-record-open must immediately follow checkout, without if or continue-on-error, and set GH_TOKEN, API_RECORD_MATRIX and literal API_RECORD_JOB_WORKFLOW: {path}.', 'e')
        if closing != len(steps) - 1 or steps[closing].get('if') != '${{ always() }}' or 'continue-on-error' in steps[closing]:
            refuse(closing, 'api-record-close must be last, with if: ${{ always() }} and no continue-on-error.', 'e')
        if first <= opening:
            refuse(first, 'the release API caller precedes api-record-open.', 'e')

    @staticmethod
    def check_forwarder_routes(row, refuse):
        """Hold the real mise caller's route set to the forwarder's stdlib-only JSON copy."""
        def pairs(entries):
            if not isinstance(entries, list) or not all(
                    isinstance(entry, dict) and set(entry) == {'method', 'route'}
                    and all(isinstance(value, str) for value in entry.values()) for entry in entries):
                return None
            return list(dict.fromkeys((entry['method'], entry['route']) for entry in entries))
        routes = pairs(row.get('forward_routes'))
        if routes is None:
            refuse('a mise caller needs forward_routes: [{method: <GET or HEAD>, route: <route template>}, ...].')
            return
        try:
            listed = pairs(json.loads(FORWARD_ROUTES.read_text()))
        except (OSError, ValueError):
            listed = None
        if listed is None:
            refuse(f'{FORWARD_ROUTES} is no JSON list of {{"method", "route"}} objects.')
            return
        for method, route in dict.fromkeys(routes + listed):
            if method not in ('GET', 'HEAD'):
                refuse(f'the forwarder route {method} {route} is no GET or HEAD: tokens are added to reads alone.')
        for method, route in listed:
            if (method, route) not in routes:
                refuse(f'{FORWARD_ROUTES} names {method} {route}, which no mise caller row of this step names in forward_routes.')
        for method, route in routes:
            if (method, route) not in listed:
                refuse(f'the mise caller row names {method} {route} in forward_routes, which {FORWARD_ROUTES} lacks.')

    def check_markers(self, path, job_id, steps, steps_node):
        """Case g: no run text of a recorded job, or of a composite action it runs, holds a marker."""
        for index, (step, node) in enumerate(zip(steps, steps_node.value)):
            for source, source_step in self.reach.sources(step, path):
                lines = str(source_step.get('run', '')).splitlines()
                number, marker = next(((n, m) for n, text in enumerate(lines, 1) for m in RECORD_MARKERS if m in text), (0, None))
                if not marker:
                    continue
                line = number + first_line(mapping_get(node, 'run')) - 1 if source == path else None
                where = f'{path}:{line}' if source == path else f'{source}, run-body line {number}'
                self.refuse(path, job_id, index + 1, node,
                            f'the run text at {where} holds the literal {marker.strip()!r}: GitHub prints a step\'s run text in '
                            'the job log, where the reading takes that line for a record that does not parse and reads the job '
                            'unreadable. Build the line from a variable instead.', 'g', line=line)

    def check_inline(self, job, steps, refuse, first):
        if job.get('permissions') != {'actions': 'read', 'packages': 'write'} or any(self.is_recorder(s) or str(s.get('uses', '')).startswith('actions/checkout@') for s in steps):
            refuse(first, 'the isolated listener keeps actions: read and packages: write, no checkout and no recorder action.', 'f')
        text = '\n'.join(str(step.get('run', '')) for step in steps)
        functions = []
        for opening in re.finditer(r'(?m)^([ \t]*)([A-Za-z_]\w*)\s*\(\)\s*\{', text):
            closing = re.search(r'(?m)^' + re.escape(opening[1]) + r'\}', text[opening.end():])
            if closing:
                end = opening.end() + closing.end()
                functions.append((opening[2], opening.start(), end, text[opening.start():end]))
        # A request function prints its api-inline lines itself, or through a function of the
        # step that prints them, called in command position. A line built from `marker=api-inline`
        # prints the marker too; case g refuses the literal marker in the run text.
        prints = lambda body: 'api-inline:' in body or ('$marker: ' in body and re.search(r'\bmarker=api-inline\b', body))
        printers = [name for name, _, _, body in functions if prints(body)]
        request_functions = [(start, end) for _, start, end, body in functions
                             if re.search(r'\bgh\s+api\s+-i\b', body) and (
                                 prints(body)
                                 or any(re.search(rf'(?m)^\s*{re.escape(name)}\b', body) for name in printers))]
        for number in raw_gh(text):
            offset = sum(len(line) + 1 for line in text.splitlines()[:number - 1])
            if not any(start <= offset < end for start, end in request_functions):
                refuse(first, 'a listener gh request is outside its inline recording function.', 'f')
        required = ('request_start', 'response', 'job_open', 'job_close',
                    'expected_request_count', 'response_count', 'last_request_seq', 'unacknowledged_ids', 'observation_digest')
        if (not prints(text) or any(part not in text for part in required) or not re.search(r'trap\s+[^\n]*\bEXIT\b', text)
                or not re.search(r'\bgh\s+api\s+-i\b', text) or '--max-redirs 0' not in text
                or any(str(s.get('uses', '')).startswith('actions/download-artifact@') for s in steps)):
            refuse(first, 'each listener request must use its inline request function (gh api -i; curl headers with --max-redirs 0), emit contract start/response objects, and close from EXIT with all five summary fields.', 'f')

    def finish(self):
        for path, job, step in self.rows:
            if (path, job, step) not in self.seen:
                self.refused_jobs.add((path, job))
                self.problem(Path(path), f'{path}:1: job {job}, step {step}: API census (c): the census names a step that does not exist.', line=1)
        if self.refused_jobs:
            print(f'API census: {len(self.refused_jobs)} refused job definition(s).')

    def report(self):
        """Rule 20's pass line: what the census holds and what it holds to its routes."""
        if not CENSUS.is_file():
            return f'API census UNKNOWN: there is no {CENSUS}, so rule 20 read no workflow'
        rows = sum(len(rows) for rows in self.rows.values())
        return (f'{CENSUS} names {rows} row(s), each of an existing step, with a row for every token grant '
                f'and default-token action; its {self.callers} API caller row(s) in {len(self.recorded)} '
                f'job(s) reach their recorder route')
