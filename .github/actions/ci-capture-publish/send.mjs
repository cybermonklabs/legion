// The publisher module of the capture phase's Node action.
//
// It holds what the Node main process (publish.mjs) and the watchdog (watchdog.mjs) share with the
// capture section of tools/ci-reading/ci-reading.py: RFC 8785 bytes, one bounded strict JSON reader,
// the closed shapes of the handoff, the retention frames, the publication records, the lifecycle
// lines and the proof-control answer, and the purpose of a run's trusted context. Each check takes
// its members, order and refusal code from the Python check of the same name, so both sides accept
// and refuse the same bytes. It also holds the P1 to P4 requests of the pinned artifact protocol,
// the guards on the hosts they go to, the decode of the runtime token's backend ids, the serial
// send of P1 to P4 over a transport and response parsers that the caller gives, and the strict
// reader of the ZIP that P2 uploads, with the checks that it holds no credential that the Node
// main process holds and that each name belongs to its artifact's closed member templates.
//
// Every refusal is a Refusal: a closed code and a reason that names members, never their values,
// so no refusal prints a token, a signed URL, a query or a body.

import { createHash } from 'node:crypto';
import fs from 'node:fs';
import zlib from 'node:zlib';

export class Refusal extends Error {
  constructor(code, reason) {
    super(`${code}: ${reason}`);
    this.name = 'Refusal';
    this.code = code;
    this.reason = reason;
  }
}

// The pinned protocol source: actions/upload-artifact at 043fb46d1a93c77aae656e7c1c64a875d1fc6a0a,
// dist/upload/index.js, which bundles @actions/artifact 6.2.0 and @azure/storage-blob 12.31.0.
export const PROTOCOL_SHA256 = 'sha256:eea594941d8ee535974e0fbc03bbdf567f3abc78194f224b93f2df9a887ee2e9';
export const SERVICE = 'github.actions.results.api.v1.ArtifactService';
// The pinned storage client's SERVICE_VERSION.
export const BLOB_SERVICE_VERSION = '2026-02-06';
export const SIGNED_ROUTE_TEMPLATE = '<signed upload URL path>';

export const SECOND_NS = 1_000_000_000n;
// Clock bounds from T0: setup ends within 600 s, the stage ceilings end the publication deadline
// within 4,756 s, and the watchdog sends TERM at 4,785 s and KILL at 4,800 s.
export const SETUP_MAX_NS = 600n * SECOND_NS;
export const DEADLINE_MAX_NS = 4_756n * SECOND_NS;
export const TERM_NS = 4_785n * SECOND_NS;
export const KILL_NS = 4_800n * SECOND_NS;
export const RETENTION_DAYS = 90;
const RETENTION_MS = RETENTION_DAYS * 86_400_000;
export const PUBLICATION_WIRE_BYTES = 88 * 1024 * 1024;
// The design's bounds on a chunk ZIP: at most 4,096 members, whose uncompressed bytes total at most 72 MiB.
export const ZIP_MEMBERS_MAX = 4_096;
export const ZIP_EXPANDED_MAX_BYTES = 72 * 1024 * 1024;
export const FRAME_MAX_BYTES = 1_024;
export const RECORD_MAX_BYTES = 4_096;
export const JSON_DEPTH_MAX = 64;
export const RECORD_TAG = 'ci-capture-publication ';
export const LIFECYCLE_TAG = 'ci-capture-lifecycle ';
// The chunk ZIP's path under RUNNER_TEMP, the one zip_path of a handoff; ci-reading.py's CAP_ZIP_PATH is the same path.
export const ZIP_PATH = 'ci-capture/chunk.zip';
// The one branch whose pushes run a proof purpose; ci-reading.py's CAP_PROOF_BRANCH is the same name.
export const PROOF_BRANCH = 'legion/ci-reading-proof';
export const STEP_MINUTES = 81;
export const STEP_MINUTES_JOB_TIMEOUT = 95;

export const PURPOSES = ['capture', 'capture_proof', 'transport_proof', 'fixture'];
export const CHUNK_PURPOSES = ['capture', 'capture_proof'];
export const PROOF_PURPOSES = ['capture_proof', 'transport_proof', 'fixture'];
export const PHASES = ['feasibility', 'discovery', 'attempts', 'jobs', 'logs', 'objects', 'finalize', 'complete'];
export const CHUNK_ARTIFACT_TEMPLATE = 'ci-capture-chunk-<hex64>-<sha1-hex40>';
// Keep this artifact-keyed table equal to ci-reading.py's CAP_MEMBER_TEMPLATES.
// Neither raw/ nor api-replay/ members are permitted.
export const MEMBER_TEMPLATES = Object.freeze({
  [CHUNK_ARTIFACT_TEMPLATE]: [
    'state/control.json', 'state/frontier-<n>.jsonl', 'state/completed-<n>.jsonl', 'state/journal-<n>.jsonl',
    'manifest.json',
  ],
  'ci-capture-publication-proof-<run_id>': ['capture-proof/label.json', 'capture-proof/payload-<n>.bin'],
  'ci-capture-fixture-<run_id>': ['capture-proof/label.json', 'capture-proof/payload-<n>.bin'],
});
export const STOP_REASONS = [
  'complete', 'stage_bound', 'reset_extension_exit', 'pace_pause_exit', 'secondary_refused', 'api_refused',
  'state_bound_exceeded', 'recovery_incomplete', 'chain_expired', 'chain_bound_exceeded', 'source_refused',
  'source_unavailable', 'feasibility_refused', 'transport_unsupported', 'retention_unsupported', 'feasibility_counted',
  'rerun_refused',
];
// Every reason the Node main process exits with, in its lifecycle exit line. A close record takes
// each but the last two, which end a run before any Python process starts: no_proof_control is a
// push whose commit holds no proof-control file (exit 0), and rerun_refused a re-run attempt.
export const EXIT_REASONS = [
  'lifecycle_watchdog', 'publication_context', 'publication_handoff', 'publication_deadline', 'publication_zip',
  'publication_transport', 'publication_refused', 'publication_response', 'publication_upload_incomplete',
  'publication_finalize_ambiguous', 'publication_confirmation', 'publication_retention', 'publication_retention_rejected',
  'publication_frame', 'capture_process_failed', 'published', 'no_handoff', 'no_proof_control', 'rerun_refused',
];
const PRE_PROCESS_REASONS = ['no_proof_control', 'rerun_refused'];
export const CLOSE_EXIT_REASONS = EXIT_REASONS.filter((reason) => !PRE_PROCESS_REASONS.includes(reason));
export const SUCCESS_REASONS = ['published', 'no_handoff', 'no_proof_control'];
export const PROVISIONAL_CODES = ['not_admitted', 'secondary_refused', 'retention_unavailable'];
export const RECORD_WRITERS = ['node', 'python'];
export const UNCERTAIN_REASONS = ['timeout', 'transport', 'truncated', 'terminated'];
export const NOT_SENT_REASONS = ['secondary_refused', 'not_admitted', 'stale_observation', 'no_reservation', 'no_check', 'no_handoff'];
export const DISPOSITIONS = ['completed', 'uncertain', 'not_sent'];
export const LIFECYCLE_KINDS = ['t0', 'watchdog_ready', 'setup_end', 'term', 'kill', 'exit'];
export const LIFECYCLE_WRITERS = ['node', 'watchdog', 'python'];
const SIGNAL_REASONS = ['deadline', 'pipe_end'];
const everyWriter = (reasons) => Object.freeze(Object.fromEntries(LIFECYCLE_WRITERS.map((writer) => [writer, reasons])));
// The closed reasons of each lifecycle kind, by writer, as ci-reading.py's CAP_LIFECYCLE_REASONS
// holds them. A start or setup mark has no reason, and a TERM or KILL names its cause: the
// deadline, or the end of the watchdog's pipe. The Node main process exits with one of
// EXIT_REASONS. The watchdog exits when no target remains, at its 15 s bound after the pipe ended,
// or on a refused start message. The Python process writes no exit line.
export const LIFECYCLE_REASONS = Object.freeze({
  t0: everyWriter([null]),
  watchdog_ready: everyWriter([null]),
  setup_end: everyWriter([null]),
  term: everyWriter(SIGNAL_REASONS),
  kill: everyWriter(SIGNAL_REASONS),
  exit: Object.freeze({ node: EXIT_REASONS, watchdog: ['no_process', 'bound', 'start_invalid'], python: [] }),
});

// The publication sends by publication_sequence: P1 to P5, and the fixture purpose's sixth send.
// route_template is the one route of a send's request and of its start record: the Twirp route the
// pinned artifact client posts to, SIGNED_ROUTE_TEMPLATE for P2's signed upload URL, whose path no
// record holds, and P5's REST route.
const TWIRP_ROUTE = `/twirp/${SERVICE}/`;
export const SENDS = Object.freeze({
  1: Object.freeze({ op: 'create', host_class: 'results', method: 'POST', route_template: `${TWIRP_ROUTE}CreateArtifact`, core_units: 0, secondary_points: 0 }),
  2: Object.freeze({ op: 'upload', host_class: 'storage', method: 'PUT', route_template: SIGNED_ROUTE_TEMPLATE, core_units: 0, secondary_points: 0 }),
  3: Object.freeze({ op: 'finalize', host_class: 'results', method: 'POST', route_template: `${TWIRP_ROUTE}FinalizeArtifact`, core_units: 0, secondary_points: 0 }),
  4: Object.freeze({ op: 'confirm', host_class: 'results', method: 'POST', route_template: `${TWIRP_ROUTE}ListArtifacts`, core_units: 0, secondary_points: 0 }),
  5: Object.freeze({ op: 'retention', host_class: 'api', method: 'GET', route_template: '/repos/{owner}/{repo}/actions/artifacts/{artifact_id}', core_units: 1, secondary_points: 1 }),
  6: Object.freeze({ op: 'twirp_error', host_class: 'results', method: 'POST', route_template: `${TWIRP_ROUTE}ListArtifacts`, core_units: 0, secondary_points: 0 }),
});
export const P5_SEQUENCE = 5;
export const PRODUCTION_SEQUENCES = [1, 2, 3, 4, 5];
export const FIXTURE_SEQUENCES = [1, 2, 3, 4, 5, 6];

export const HANDOFF_MEMBERS = [
  'schema_version', 'handoff_id', 'profile_sha256', 'purpose', 'request_digest', 'reader_branch', 'reader_revision',
  'repository', 'repository_id', 'run_id', 'run_attempt', 'sequence', 'artifact_name', 'zip_path', 'zip_length',
  'zip_sha256', 'clock', 'requested_at', 'requested_expires_at', 'reservations', 'secondary_refused',
];
export const PROFILE_MEMBERS = ['protocol_sha256', 'publish_mjs_sha256', 'send_mjs_sha256', 'watchdog_mjs_sha256'];
export const CLOCK_MEMBERS = ['t0_ns', 'setup_end_ns', 'deadline_ns', 'term_ns', 'kill_ns'];
export const RESERVATION_MEMBERS = [
  'publication_sequence', 'op', 'host_class', 'method', 'max_request_bytes', 'max_response_bytes', 'core_units', 'secondary_points',
];
export const FRAME_MEMBERS = Object.freeze({
  handoff_ready: ['schema_version', 'type', 'handoff_id'],
  no_handoff: ['schema_version', 'type', 'stop_reason'],
  retention_check: ['schema_version', 'type', 'handoff_id', 'artifact_id'],
  retention_result: ['schema_version', 'type', 'handoff_id', 'artifact_id', 'state', 'expires_at', 'failure_code'],
});
export const RECORD_COMMON_MEMBERS = [
  'schema_version', 'kind', 'writer', 'run_id', 'run_attempt', 'purpose', 'handoff_id', 'profile_sha256',
  'publication_sequence', 'op', 't0_ns',
];
export const RECORD_KIND_MEMBERS = Object.freeze({
  start: ['host_class', 'method', 'route_template', 'reservation', 'start_ns', 'started_at'],
  end: ['status', 'request_bytes', 'response_header_bytes', 'response_body_bytes', 'rate', 'end_ns', 'ended_at'],
  uncertain: ['reason', 'request_bytes', 'response_header_bytes', 'response_body_bytes', 'end_ns', 'ended_at'],
  handoff: ['handoff'],
  not_sent: ['reason', 'at_ns', 'at'],
  close: ['dispositions', 'p5_sequence', 'retention', 'exit_reason', 'finish_ns', 'finished_at'],
});
export const RECORD_RESERVATION_MEMBERS = ['core_units', 'secondary_points', 'max_request_bytes', 'max_response_bytes'];
export const RECORD_RATE_MEMBERS = ['resource', 'limit', 'remaining', 'used', 'reset'];
export const CLOSE_RETENTION_MEMBERS = ['state', 'failure_code'];
export const LIFECYCLE_MEMBERS = ['schema_version', 'kind', 'writer', 't0_ns', 'at_ns', 'at', 'pids', 'reason'];
export const PROOF_CONTROL_MEMBERS = ['schema_version', 'purpose', 'control', 'consumer_control'];
export const PROOF_CONTROL_ANSWER_MEMBERS = ['schema_version', 'present', 'purpose', 'control', 'consumer_control', 'step_minutes'];

// The environment of the Python process and its descendants: exactly these names and those of
// RECORDER_ENV, each only when set, and CI_CAPTURE_LIFECYCLE. No ACTIONS_ or INPUT_ variable is
// among them.
export const PYTHON_ENV = [
  'PATH', 'HOME', 'LANG', 'TZ', 'RUNNER_TEMP', 'GITHUB_WORKSPACE', 'GITHUB_REPOSITORY', 'GITHUB_REPOSITORY_ID',
  'GITHUB_RUN_ID', 'GITHUB_RUN_ATTEMPT', 'GITHUB_JOB', 'GITHUB_REF', 'GITHUB_EVENT_NAME', 'GITHUB_SHA',
  'GITHUB_WORKFLOW_REF', 'GITHUB_API_URL', 'GITHUB_RETENTION_DAYS',
];
// The recorder's non-secret names that PYTHON_ENV does not hold: the id of the action step and the
// commit of the workflow file. The recorder reads these, RUNNER_TEMP and the GITHUB_* context names
// of PYTHON_ENV, and keeps its state on disk under $RUNNER_TEMP/api-record/.
export const RECORDER_ENV = ['GITHUB_ACTION', 'GITHUB_WORKFLOW_SHA'];
export const LIFECYCLE_ENV = 'CI_CAPTURE_LIFECYCLE';

const H_PATTERN = /^sha256:[0-9a-f]{64}$/;
const PD_PATTERN = /^[1-9][0-9]*$/;
const NS_PATTERN = /^(0|[1-9][0-9]*)$/;
const OID_PATTERN = /^[0-9a-f]{40}$/;
const UTC_PATTERN = /^([0-9]{4})-([0-9]{2})-([0-9]{2})T([0-9]{2}):([0-9]{2}):([0-9]{2})Z$/;
const REPOSITORY_PATTERN = /^[A-Za-z0-9_.-]+\/[A-Za-z0-9_.-]+$/;
const CONSUMER_CONTROL_PATTERN = /^[a-z0-9_]{1,64}$/;
const BACKEND_ID_PATTERN = /^[0-9A-Za-z-]{1,128}$/;
const JWT_PART_PATTERN = /^[A-Za-z0-9_-]+$/;

function require_(condition, code, reason) {
  if (!condition) throw new Refusal(code, reason);
}

export function isObject(value) {
  if (value === null || typeof value !== 'object' || Array.isArray(value)) return false;
  const prototype = Object.getPrototypeOf(value);
  return prototype === Object.prototype || prototype === null;
}

function own(value, name) {
  return Object.hasOwn(value, name) ? value[name] : undefined;
}

export function inSet(value, choices) {
  return (value === null && choices.includes(null)) || (typeof value === 'string' && choices.includes(value));
}

export function isInt(value) {
  return typeof value === 'number' && Number.isSafeInteger(value);
}

export function isH(value) {
  return typeof value === 'string' && H_PATTERN.test(value);
}

export function isPD(value) {
  return typeof value === 'string' && PD_PATTERN.test(value);
}

export function isNS(value) {
  return typeof value === 'string' && NS_PATTERN.test(value);
}

export function isOid(value) {
  return typeof value === 'string' && OID_PATTERN.test(value);
}

export function isRepository(value) {
  return typeof value === 'string' && REPOSITORY_PATTERN.test(value);
}

export function isText(value) {
  return typeof value === 'string' && value !== '';
}

function daysIn(year, month) {
  if (month === 2) return (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0 ? 29 : 28;
  return [4, 6, 9, 11].includes(month) ? 30 : 31;
}

// The milliseconds since the epoch of a real UTC date at whole seconds, YYYY-MM-DDTHH:MM:SSZ, or null.
export function utcMs(value) {
  if (typeof value !== 'string') return null;
  const match = UTC_PATTERN.exec(value);
  if (match === null) return null;
  const [year, month, day, hour, minute, second] = match.slice(1).map(Number);
  if (year < 1 || month < 1 || month > 12 || day < 1 || day > daysIn(year, month) || hour > 23 || minute > 59 || second > 59) return null;
  const date = new Date(0);
  date.setUTCFullYear(year, month - 1, day);
  date.setUTCHours(hour, minute, second, 0);
  return date.getTime();
}

// A UTC time at whole seconds.
export function utcAt(date = new Date()) {
  return date.toISOString().slice(0, 19) + 'Z';
}

// The integer of a *_ns member: a JSON string 0|[1-9][0-9]*, never a number, parsed before any arithmetic.
export function parseNS(value, code = 'ns_invalid', name = 'value') {
  if (isNS(value)) return BigInt(value);
  throw new Refusal(code, `${name} is not a canonical decimal string of nanoseconds`);
}

export function requireMembers(value, members, code, name) {
  require_(isObject(value), code, `${name} is not an object`);
  const missing = members.filter((member) => !Object.hasOwn(value, member));
  require_(missing.length === 0, code, `${name} lacks ${missing.join(', ')}`);
  const count = Object.keys(value).length;
  require_(count === members.length, code, `${name} holds ${count - members.length} unknown member(s)`);
}

function requireInteger(value, code, name, minimum) {
  require_(isInt(value) && value >= minimum, code, `${name} is not an integer of at least ${minimum}`);
}

function requireExact(value, expected, code, name) {
  require_(isInt(value) && value === expected, code, `${name} is not the integer ${expected}`);
}

function requireUtc(value, code, name) {
  const time = utcMs(value);
  require_(time !== null, code, `${name} is not a UTC time at whole seconds`);
  return time;
}

// One strict JSON value. It refuses a byte order mark, invalid UTF-8, a lone surrogate, a duplicate
// member at any depth, NaN and Infinity, every number that is not an integer, every integer beyond
// 2^53 - 1 (no closed shape holds one), nesting deeper than JSON_DEPTH_MAX and anything after the
// value but whitespace. A member named __proto__ stays an own member.
class StrictReader {
  constructor(text, code) {
    this.text = text;
    this.at = 0;
    this.code = code;
  }

  fail(reason) {
    throw new Refusal(this.code, reason);
  }

  space() {
    const { text } = this;
    while (this.at < text.length) {
      const char = text.charCodeAt(this.at);
      if (char !== 0x20 && char !== 0x09 && char !== 0x0a && char !== 0x0d) break;
      this.at += 1;
    }
  }

  document() {
    this.space();
    const value = this.value(0);
    this.space();
    if (this.at !== this.text.length) this.fail('not one strict JSON value');
    return value;
  }

  value(depth) {
    const char = this.text[this.at];
    if (char === '{') return this.object(depth + 1);
    if (char === '[') return this.array(depth + 1);
    if (char === '"') return this.string();
    if (char === '-' || (char >= '0' && char <= '9')) return this.number();
    for (const [word, value] of [['true', true], ['false', false], ['null', null]]) {
      if (this.text.startsWith(word, this.at)) {
        this.at += word.length;
        return value;
      }
    }
    if (this.text.startsWith('NaN', this.at) || this.text.startsWith('Infinity', this.at)) this.fail('NaN or Infinity');
    return this.fail('not one strict JSON value');
  }

  object(depth) {
    if (depth > JSON_DEPTH_MAX) this.fail(`nesting deeper than ${JSON_DEPTH_MAX}`);
    this.at += 1;
    const value = {};
    const names = new Set();
    this.space();
    if (this.text[this.at] === '}') {
      this.at += 1;
      return value;
    }
    for (;;) {
      this.space();
      if (this.text[this.at] !== '"') this.fail('not one strict JSON value');
      const name = this.string();
      if (names.has(name)) this.fail('a duplicate member');
      names.add(name);
      this.space();
      if (this.text[this.at] !== ':') this.fail('not one strict JSON value');
      this.at += 1;
      this.space();
      Object.defineProperty(value, name, { value: this.value(depth), enumerable: true, writable: true, configurable: true });
      this.space();
      const char = this.text[this.at];
      this.at += 1;
      if (char === '}') return value;
      if (char !== ',') this.fail('not one strict JSON value');
    }
  }

  array(depth) {
    if (depth > JSON_DEPTH_MAX) this.fail(`nesting deeper than ${JSON_DEPTH_MAX}`);
    this.at += 1;
    const value = [];
    this.space();
    if (this.text[this.at] === ']') {
      this.at += 1;
      return value;
    }
    for (;;) {
      this.space();
      value.push(this.value(depth));
      this.space();
      const char = this.text[this.at];
      this.at += 1;
      if (char === ']') return value;
      if (char !== ',') this.fail('not one strict JSON value');
    }
  }

  string() {
    const { text } = this;
    this.at += 1;
    let out = '';
    let from = this.at;
    for (;;) {
      if (this.at >= text.length) this.fail('an unterminated string');
      const char = text.charCodeAt(this.at);
      if (char === 0x22) break;
      if (char < 0x20) this.fail('a control character in a string');
      if (char !== 0x5c) {
        this.at += 1;
        continue;
      }
      out += text.slice(from, this.at);
      const escape = text[this.at + 1];
      if (ESCAPES.has(escape)) {
        out += ESCAPES.get(escape);
        this.at += 2;
      } else if (escape === 'u' && /^[0-9A-Fa-f]{4}$/.test(text.slice(this.at + 2, this.at + 6))) {
        out += String.fromCharCode(Number.parseInt(text.slice(this.at + 2, this.at + 6), 16));
        this.at += 6;
      } else {
        this.fail('an invalid escape');
      }
      from = this.at;
    }
    out += text.slice(from, this.at);
    this.at += 1;
    if (!out.isWellFormed()) this.fail('a lone surrogate');
    return out;
  }

  number() {
    NUMBER.lastIndex = this.at;
    const match = NUMBER.exec(this.text);
    if (match === null) this.fail('not one strict JSON value');
    if (match[1] !== undefined || match[2] !== undefined) this.fail('a number that is not an integer');
    this.at = NUMBER.lastIndex;
    const value = Number(match[0]);
    if (!Number.isSafeInteger(value)) this.fail('an integer beyond 2^53 - 1');
    return value === 0 ? 0 : value;
  }
}

const ESCAPES = new Map([['"', '"'], ['\\', '\\'], ['/', '/'], ['b', '\b'], ['f', '\f'], ['n', '\n'], ['r', '\r'], ['t', '\t']]);
const NUMBER = /-?(?:0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?/y;
const UTF8 = new TextDecoder('utf-8', { fatal: true, ignoreBOM: true });

export function strictParse(data, code = 'json_invalid') {
  let text;
  if (data instanceof Uint8Array) {
    require_(!(data.length >= 3 && data[0] === 0xef && data[1] === 0xbb && data[2] === 0xbf), code, 'a byte order mark');
    try {
      text = UTF8.decode(data);
    } catch {
      throw new Refusal(code, 'invalid UTF-8');
    }
  } else if (typeof data === 'string') {
    text = data;
  } else {
    throw new Refusal(code, 'not JSON text');
  }
  require_(!text.startsWith('\ufeff'), code, 'a byte order mark');
  return new StrictReader(text, code).document();
}

const JCS_ESCAPES = new Map([['"', '\\"'], ['\\', '\\\\'], ['\b', '\\b'], ['\t', '\\t'], ['\n', '\\n'], ['\f', '\\f'], ['\r', '\\r']]);

function jcsString(text) {
  require_(text.isWellFormed(), 'jcs_invalid', 'a lone surrogate');
  return '"' + text.replace(/["\\\u0000-\u001f]/g, (char) => JCS_ESCAPES.get(char) ?? `\\u${char.charCodeAt(0).toString(16).padStart(4, '0')}`) + '"';
}

function jcsAppend(value, parts) {
  if (value === null) parts.push('null');
  else if (value === true) parts.push('true');
  else if (value === false) parts.push('false');
  else if (typeof value === 'number') {
    require_(Number.isSafeInteger(value), 'jcs_invalid', Number.isInteger(value) ? 'an integer beyond 2^53 - 1' : 'a number that is not an integer');
    parts.push(String(value === 0 ? 0 : value));
  } else if (typeof value === 'string') parts.push(jcsString(value));
  else if (Array.isArray(value)) {
    parts.push('[');
    value.forEach((item, index) => {
      if (index) parts.push(',');
      jcsAppend(item, parts);
    });
    parts.push(']');
  } else if (isObject(value)) {
    parts.push('{');
    // RFC 8785 orders member names by their UTF-16 code units, which is how JavaScript compares strings.
    Object.keys(value).sort().forEach((name, index) => {
      if (index) parts.push(',');
      parts.push(jcsString(name), ':');
      jcsAppend(value[name], parts);
    });
    parts.push('}');
  } else {
    throw new Refusal('jcs_invalid', `a ${typeof value}, which these shapes never hold`);
  }
}

// The RFC 8785 bytes of a value of null, booleans, safe integers, strings, arrays and plain objects.
export function jcs(value) {
  const parts = [];
  jcsAppend(value, parts);
  return Buffer.from(parts.join(''), 'utf8');
}

function jcsAs(value, code) {
  try {
    return jcs(value);
  } catch (error) {
    if (error instanceof Refusal) throw new Refusal(code, error.reason);
    throw error;
  }
}

export function h(data) {
  return 'sha256:' + createHash('sha256').update(data).digest('hex');
}

function templatePattern(template) {
  let pattern = template.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  for (const [token, expression] of [
    ['<hex64>', '[0-9a-f]{64}'], ['<sha1-hex40>', '[0-9a-f]{40}'],
    ['<run_id>', '[1-9][0-9]*'], ['<n>', '(0|[1-9][0-9]{0,3})'],
  ]) pattern = pattern.replace(token, expression);
  // Unlike $, this end assertion cannot match just before a trailing newline.
  return new RegExp(`^(?:${pattern})(?![\\s\\S])`);
}

const ARTIFACT_PATTERNS = Object.entries(MEMBER_TEMPLATES).map(([template]) => [template, templatePattern(template)]);
const MEMBER_PATTERNS = Object.fromEntries(Object.entries(MEMBER_TEMPLATES).map(([artifact, members]) => [
  artifact, members.map((template) => [template, templatePattern(template)]),
]));

export function artifactTemplates(name) {
  return typeof name === 'string' ? ARTIFACT_PATTERNS.filter(([, pattern]) => pattern.test(name)).map(([template]) => template) : [];
}

export function checkZipMembers(members, artifactName) {
  const code = 'publication_zip';
  const templates = artifactTemplates(artifactName);
  require_(templates.length === 1, code, 'artifact_name matches no closed template');
  const [artifact] = templates;
  let final = false;
  if (artifact === CHUNK_ARTIFACT_TEMPLATE) {
    const controls = members.filter((member) => member.name === 'state/control.json');
    require_(controls.length === 1, code, 'the chunk must hold exactly one state/control.json');
    // This is the one control member Node reads: phase decides whether manifest.json is legal.
    // Python's packer and accepting reader own the rest of the control shape, not this publisher.
    const control = strictParse(controls[0].data, code);
    require_(isObject(control) && inSet(own(control, 'phase'), PHASES), code, 'control.phase is not a closed phase');
    final = control.phase === 'complete';
  }
  const seen = new Set();
  const nextNumber = new Map();
  for (const member of members) {
    const { name } = member;
    require_(typeof name === 'string' && !seen.has(name), code, 'a member name is invalid or repeated');
    seen.add(name);
    const matches = MEMBER_PATTERNS[artifact].map(([template, pattern]) => [template, pattern.exec(name)]).filter(([, match]) => match !== null);
    require_(matches.length === 1, code, 'a member name matches no closed template');
    const [[template, match]] = matches;
    if (template.includes('<n>')) {
      const number = Number(match[1]);
      require_(number === (nextNumber.get(template) ?? 0), code, 'member numbers are not contiguous from zero in ZIP order');
      nextNumber.set(template, number + 1);
    }
  }
  if (artifact === CHUNK_ARTIFACT_TEMPLATE) {
    require_(seen.has('manifest.json') === final, code, 'manifest.json must occur exactly in a complete chunk');
  } else {
    require_(members.length >= 2 && members[0].name === 'capture-proof/label.json',
      code, 'a proof must start with its only label and hold at least one payload');
  }
}

export function sequences(purpose) {
  return purpose === 'fixture' ? FIXTURE_SEQUENCES : PRODUCTION_SEQUENCES;
}

// H of the pinned protocol source and the three action files that make the publisher.
export function profileSha256(profile) {
  const code = 'publication_handoff';
  requireMembers(profile, PROFILE_MEMBERS, code, 'the profile');
  for (const name of PROFILE_MEMBERS) require_(isH(profile[name]), code, `${name} is not H`);
  return h(jcs(profile));
}

function withoutHandoffId(handoff) {
  return Object.fromEntries(Object.entries(handoff).filter(([name]) => name !== 'handoff_id'));
}

export function handoffId(handoff) {
  return h(jcs(withoutHandoffId(handoff)));
}

export function artifactName(handoff) {
  const { purpose } = handoff;
  if (CHUNK_PURPOSES.includes(purpose)) return `ci-capture-chunk-${handoff.request_digest.slice('sha256:'.length)}-${handoff.reader_revision}`;
  if (purpose === 'transport_proof') return `ci-capture-publication-proof-${handoff.run_id}`;
  return `ci-capture-fixture-${handoff.run_id}`;
}

// The integers of the handoff clock, checked against the bounds from T0.
export function checkClock(value, code) {
  requireMembers(value, CLOCK_MEMBERS, code, 'clock');
  const ns = Object.fromEntries(CLOCK_MEMBERS.map((name) => [name, parseNS(value[name], code, `clock.${name}`)]));
  const t0 = ns.t0_ns;
  require_(t0 <= ns.setup_end_ns && ns.setup_end_ns <= t0 + SETUP_MAX_NS, code, 'clock.setup_end_ns is not within 600 s after t0_ns');
  require_(
    ns.setup_end_ns < ns.deadline_ns && ns.deadline_ns <= t0 + DEADLINE_MAX_NS,
    code,
    'clock.deadline_ns is not after setup_end_ns and within 4,756 s after t0_ns',
  );
  require_(ns.term_ns === t0 + TERM_NS, code, 'clock.term_ns is not t0_ns + 4,785 s');
  require_(ns.kill_ns === t0 + KILL_NS, code, 'clock.kill_ns is not t0_ns + 4,800 s');
  return ns;
}

function checkExpiry(requestedAt, requestedExpiresAt, code) {
  const at = requireUtc(requestedAt, code, 'requested_at');
  const expires = requireUtc(requestedExpiresAt, code, 'requested_expires_at');
  require_(expires === at + RETENTION_MS, code, 'requested_expires_at is not requested_at plus 90 days');
}

// The total byte bound of reservations that are exactly the given sends, in order.
export function checkReservations(value, wanted, code) {
  require_(
    Array.isArray(value) && value.length === wanted.length,
    code,
    `reservations are not exactly the sends ${wanted[0]} to ${wanted[wanted.length - 1]}`,
  );
  let total = 0;
  value.forEach((reservation, index) => {
    const name = `reservations[${index}]`;
    const sequence = wanted[index];
    requireMembers(reservation, RESERVATION_MEMBERS, code, name);
    requireExact(reservation.publication_sequence, sequence, code, `${name}.publication_sequence`);
    const send = SENDS[sequence];
    require_(reservation.op === send.op, code, `${name}.op is not ${send.op}`);
    require_(reservation.host_class === send.host_class, code, `${name}.host_class is not ${send.host_class}`);
    require_(reservation.method === send.method, code, `${name}.method is not ${send.method}`);
    requireExact(reservation.core_units, send.core_units, code, `${name}.core_units`);
    requireExact(reservation.secondary_points, send.secondary_points, code, `${name}.secondary_points`);
    for (const member of ['max_request_bytes', 'max_response_bytes']) {
      requireInteger(reservation[member], code, `${name}.${member}`, 0);
      total += reservation[member];
    }
  });
  require_(total <= PUBLICATION_WIRE_BYTES, code, 'the reserved byte bounds pass 88 MiB');
  return total;
}

// The members of a handoff that the platform context and the purpose fix.
export const HANDOFF_CONTEXT_MEMBERS = ['repository', 'repository_id', 'run_id', 'purpose', 'reader_branch', 'reader_revision'];

// The closed publication handoff, as ci-reading.py's cap_check_handoff checks it. With
// profileSha256, nowNs (a BigInt) or context ({repository, repository_id, run_id, purpose,
// reader_branch, reader_revision, t0_ns}), it also checks the pinned profile, the deadline and the
// run. Every refusal is publication_handoff: no send may follow a handoff that fails any check.
export function checkHandoff(obj, { profileSha256: profile, nowNs, context } = {}) {
  const code = 'publication_handoff';
  requireMembers(obj, HANDOFF_MEMBERS, code, 'the handoff');
  requireExact(obj.schema_version, 1, code, 'schema_version');
  const { purpose } = obj;
  require_(inSet(purpose, PURPOSES), code, 'purpose is not a capture purpose');
  require_(isH(obj.handoff_id), code, 'handoff_id is not H');
  require_(isH(obj.profile_sha256), code, 'profile_sha256 is not H');
  if (CHUNK_PURPOSES.includes(purpose)) {
    require_(isH(obj.request_digest), code, `request_digest is not H for purpose ${purpose}`);
    requireInteger(obj.sequence, code, 'sequence', 0);
  } else {
    require_(obj.request_digest === null, code, `request_digest is not null for purpose ${purpose}`);
    require_(obj.sequence === null, code, `sequence is not null for purpose ${purpose}`);
  }
  require_(isText(obj.reader_branch), code, 'reader_branch is not a branch name');
  require_(isOid(obj.reader_revision), code, 'reader_revision is not 40 lowercase hexadecimal digits');
  require_(typeof obj.repository === 'string' && REPOSITORY_PATTERN.test(obj.repository), code, 'repository is not owner/name');
  require_(isPD(obj.repository_id), code, 'repository_id is not a positive decimal string');
  require_(isPD(obj.run_id), code, 'run_id is not a positive decimal string');
  requireExact(obj.run_attempt, 1, code, 'run_attempt');
  require_(obj.artifact_name === artifactName(obj), code, `artifact_name is not the name of purpose ${purpose}`);
  require_(artifactTemplates(obj.artifact_name).length === 1, code, 'artifact_name matches no closed template');
  require_(obj.zip_path === ZIP_PATH, code, `zip_path is not ${ZIP_PATH}`);
  requireInteger(obj.zip_length, code, 'zip_length', 1);
  require_(isH(obj.zip_sha256), code, 'zip_sha256 is not H');
  const clock = checkClock(obj.clock, code);
  checkExpiry(obj.requested_at, obj.requested_expires_at, code);
  checkReservations(obj.reservations, sequences(purpose), code);
  require_(typeof obj.secondary_refused === 'boolean', code, 'secondary_refused is not a boolean');
  require_(obj.handoff_id === h(jcsAs(withoutHandoffId(obj), code)), code, 'handoff_id is not the SHA-256 of the handoff without it');
  if (profile !== undefined) require_(obj.profile_sha256 === profile, code, "profile_sha256 is not the pinned profile's");
  if (nowNs !== undefined) require_(nowNs < clock.deadline_ns, code, 'the publication deadline has passed');
  if (context !== undefined) {
    for (const name of HANDOFF_CONTEXT_MEMBERS) require_(obj[name] === context[name], code, `${name} is not the run's`);
    require_(obj.clock.t0_ns === context.t0_ns, code, "clock.t0_ns is not the Node main process's T0");
  }
  return obj;
}

export function parseHandoff(data, options = {}) {
  return checkHandoff(strictParse(data, 'publication_handoff'), options);
}

// The handoff file as the Node main process accepts it before any send: mode 0600, exactly the
// RFC 8785 bytes of a checked handoff bound to the run, named by the handoff_ready frame, with a
// P2 reservation that holds the ZIP. checkHandoff takes only the zip_path ZIP_PATH, which is
// inside RUNNER_TEMP.
export function acceptHandoff(data, { mode, frameHandoffId, ...options }) {
  const code = 'publication_handoff';
  require_(mode === 0o600, code, 'the handoff file is not of mode 0600');
  const handoff = parseHandoff(data, options);
  require_(jcs(handoff).equals(data), code, 'the handoff file is not the RFC 8785 bytes of its value');
  require_(handoff.handoff_id === frameHandoffId, code, 'the handoff_ready frame names another handoff_id');
  const upload = handoff.reservations.find((reservation) => reservation.publication_sequence === 2);
  require_(upload.max_request_bytes >= handoff.zip_length, code, "the ZIP passes P2's reserved request bytes");
  return handoff;
}

const ZIP_LOCAL_SIGNATURE = 0x04034b50;
const ZIP_CENTRAL_SIGNATURE = 0x02014b50;
const ZIP_END_SIGNATURE = 0x06054b50;
const ZIP64_LOCATOR_SIGNATURE = 0x07064b50;
const ZIP_LOCAL_SIZE = 30;
const ZIP_CENTRAL_SIZE = 46;
const ZIP_END_SIZE = 22;
const ZIP64_LOCATOR_SIZE = 20;
const ZIP_COMMENT_MAX = 0xffff;
const ZIP64_EXTRA_ID = 0x0001;
// General purpose flag bits 0, 6 and 13: an encrypted member, strong encryption and an encrypted
// central directory.
const ZIP_ENCRYPTION_FLAGS = 0x2041;
// The only other flag bits read: 1 and 2, deflate's compression option, and 11, a UTF-8 name. Bit 3,
// a data descriptor after the data, is refused: its local header holds no sizes or CRC-32 to agree
// with the central directory entry's.
const ZIP_READ_FLAGS = 0x0806;
const ZIP_STORED = 0;
const ZIP_DEFLATED = 8;

// The extra field of a header: a list of records, each a 2-byte id, a 2-byte size and that many
// bytes, none of them the ZIP64 record.
function checkZipExtra(zip, start, length, name) {
  const code = 'publication_zip';
  const end = start + length;
  let at = start;
  while (at < end) {
    require_(at + 4 <= end && at + 4 + zip.readUInt16LE(at + 2) <= end, code, `the extra field of ${name} is not a list of records`);
    require_(zip.readUInt16LE(at) !== ZIP64_EXTRA_ID, code, `${name} holds a ZIP64 extra field`);
    at += 4 + zip.readUInt16LE(at + 2);
  }
}

// The names and uncompressed bytes of each member of a ZIP held in memory, in central directory order, read
// strictly: one end-of-central-directory record and no ZIP64 marker, a central directory that ends
// where that record begins, and local records that follow each other from the first byte to the
// central directory, each agreeing with its central entry. It reads methods 0 (stored) and 8
// (deflate), at most ZIP_MEMBERS_MAX members whose declared sizes total at most
// ZIP_EXPANDED_MAX_BYTES, checked before any inflation, and each member's data must have its
// declared sizes and CRC-32. Every refusal is publication_zip and names a member by its index.
export function readZip(zip) {
  const code = 'publication_zip';
  let end = -1;
  for (let at = zip.length - ZIP_END_SIZE; at >= 0 && at >= zip.length - ZIP_END_SIZE - ZIP_COMMENT_MAX; at -= 1) {
    if (zip.readUInt32LE(at) === ZIP_END_SIGNATURE && at + ZIP_END_SIZE + zip.readUInt16LE(at + 20) === zip.length) {
      end = at;
      break;
    }
  }
  require_(end >= 0, code, 'the ZIP has no end-of-central-directory record');
  require_(end < ZIP64_LOCATOR_SIZE || zip.readUInt32LE(end - ZIP64_LOCATOR_SIZE) !== ZIP64_LOCATOR_SIGNATURE, code, 'the ZIP has a ZIP64 locator');
  const disk = zip.readUInt16LE(end + 4);
  const directoryDisk = zip.readUInt16LE(end + 6);
  const diskEntries = zip.readUInt16LE(end + 8);
  const entries = zip.readUInt16LE(end + 10);
  const directorySize = zip.readUInt32LE(end + 12);
  const directoryOffset = zip.readUInt32LE(end + 16);
  require_(
    ![disk, directoryDisk, diskEntries, entries].includes(0xffff) && directorySize !== 0xffffffff && directoryOffset !== 0xffffffff,
    code,
    'the end-of-central-directory record holds a ZIP64 marker',
  );
  require_(disk === 0 && directoryDisk === 0 && diskEntries === entries, code, 'the ZIP spans more than one disk');
  require_(entries <= ZIP_MEMBERS_MAX, code, `the ZIP has more than ${ZIP_MEMBERS_MAX} members`);
  require_(directoryOffset + directorySize === end, code, 'the central directory does not end where the end-of-central-directory record begins');

  const members = [];
  let total = 0;
  let at = directoryOffset;
  for (let index = 0; index < entries; index += 1) {
    const name = `member ${index}`;
    require_(at + ZIP_CENTRAL_SIZE <= end && zip.readUInt32LE(at) === ZIP_CENTRAL_SIGNATURE, code, `the central directory has no entry for ${name}`);
    const flags = zip.readUInt16LE(at + 8);
    const method = zip.readUInt16LE(at + 10);
    const compressedSize = zip.readUInt32LE(at + 20);
    const size = zip.readUInt32LE(at + 24);
    const nameLength = zip.readUInt16LE(at + 28);
    const extraLength = zip.readUInt16LE(at + 30);
    const startDisk = zip.readUInt16LE(at + 34);
    const offset = zip.readUInt32LE(at + 42);
    const next = at + ZIP_CENTRAL_SIZE + nameLength + extraLength + zip.readUInt16LE(at + 32);
    require_(next <= end, code, `the central directory entry of ${name} passes the central directory`);
    require_((flags & ZIP_ENCRYPTION_FLAGS) === 0, code, `${name} is encrypted`);
    require_(method === ZIP_STORED || method === ZIP_DEFLATED, code, `${name} has compression method ${method}, neither stored nor deflate`);
    require_(
      compressedSize !== 0xffffffff && size !== 0xffffffff && offset !== 0xffffffff && startDisk !== 0xffff,
      code,
      `the central directory entry of ${name} holds a ZIP64 marker`,
    );
    checkZipExtra(zip, at + ZIP_CENTRAL_SIZE + nameLength, extraLength, `the central directory entry of ${name}`);
    require_((flags & ~ZIP_READ_FLAGS) === 0, code, `${name} has a general purpose flag that this reader does not read`);
    require_(startDisk === 0, code, `${name} starts on another disk`);
    require_(method === ZIP_DEFLATED || compressedSize === size, code, `${name} is stored with two different sizes`);
    total += size;
    require_(total <= ZIP_EXPANDED_MAX_BYTES, code, `the members' uncompressed bytes pass ${ZIP_EXPANDED_MAX_BYTES} bytes`);
    members.push({
      flags, method, crc: zip.readUInt32LE(at + 16), compressedSize, size, offset,
      name: zip.subarray(at + ZIP_CENTRAL_SIZE, at + ZIP_CENTRAL_SIZE + nameLength),
    });
    at = next;
  }
  require_(at === end, code, 'the central directory holds bytes after its last entry');

  const contents = [];
  let expected = 0;
  members.forEach((member, index) => {
    const name = `member ${index}`;
    require_(member.offset === expected, code, `the local header of ${name} does not start where the record before it ends`);
    require_(expected + ZIP_LOCAL_SIZE <= directoryOffset && zip.readUInt32LE(expected) === ZIP_LOCAL_SIGNATURE, code, `${name} has no local header`);
    const nameLength = zip.readUInt16LE(expected + 26);
    const extraLength = zip.readUInt16LE(expected + 28);
    const start = expected + ZIP_LOCAL_SIZE + nameLength + extraLength;
    const stop = start + member.compressedSize;
    require_(stop <= directoryOffset, code, `the data of ${name} passes the central directory`);
    require_(
      zip.readUInt16LE(expected + 6) === member.flags && zip.readUInt16LE(expected + 8) === member.method
      && zip.readUInt32LE(expected + 14) === member.crc && zip.readUInt32LE(expected + 18) === member.compressedSize
      && zip.readUInt32LE(expected + 22) === member.size
      && zip.subarray(expected + ZIP_LOCAL_SIZE, expected + ZIP_LOCAL_SIZE + nameLength).equals(member.name),
      code,
      `the local header of ${name} disagrees with its central directory entry`,
    );
    checkZipExtra(zip, expected + ZIP_LOCAL_SIZE + nameLength, extraLength, `the local header of ${name}`);
    let content = zip.subarray(start, stop);
    if (member.method === ZIP_DEFLATED) {
      let inflated;
      try {
        // One byte past the declared size tells an overrun from an exact fit.
        inflated = zlib.inflateRawSync(content, { info: true, maxOutputLength: member.size + 1 });
      } catch {
        throw new Refusal(code, `${name} is not a deflate stream within its declared size`);
      }
      require_(inflated.engine.bytesWritten === content.length, code, `the deflate stream of ${name} ends before its declared compressed size`);
      content = inflated.buffer;
    }
    require_(content.length === member.size, code, `${name} does not expand to its declared size`);
    require_(zlib.crc32(content) === member.crc, code, `the CRC-32 of ${name} is not its declared CRC-32`);
    contents.push({ name: member.name.toString('utf8'), data: content });
    expected = stop;
  });
  require_(expected === directoryOffset, code, 'the local records do not end where the central directory begins');
  return contents;
}

// Refuse a ZIP that holds the exact value of a credential this process holds: in the ZIP's own
// bytes, which hold every name, comment, extra field and stored member, or in a member's
// uncompressed bytes, which a deflated member hides from that search. It skips an absent or empty
// value. Its reason names neither the credential nor any content, only a member's index.
export function checkZipCredentials(zip, credentials) {
  const code = 'publication_zip';
  const contents = readZip(zip);
  for (const credential of credentials) {
    if (!isText(credential)) continue;
    const value = Buffer.from(credential, 'utf8');
    require_(!zip.includes(value), code, 'the ZIP holds a credential this process holds');
    contents.forEach((member, index) => {
      require_(!member.data.includes(value), code, `member ${index} of the ZIP holds a credential this process holds`);
    });
  }
  return contents;
}

export function retentionResultValid(state, expiresAt, failureCode) {
  if (state === 'verified') return utcMs(expiresAt) !== null && failureCode === null;
  if (state === 'provisional') return expiresAt === null && inSet(failureCode, PROVISIONAL_CODES);
  if (state === 'rejected' && failureCode === 'metadata_invalid') return expiresAt === null;
  if (state === 'rejected' && failureCode === 'retention_short') return utcMs(expiresAt) !== null;
  return false;
}

export function checkFrame(obj) {
  const code = 'publication_frame';
  require_(isObject(obj) && inSet(own(obj, 'type'), Object.keys(FRAME_MEMBERS)), code, 'the frame has no known type');
  const type = obj.type;
  requireMembers(obj, FRAME_MEMBERS[type], code, type);
  requireExact(obj.schema_version, 1, code, `${type}.schema_version`);
  if (type === 'no_handoff') {
    require_(inSet(obj.stop_reason, STOP_REASONS), code, 'no_handoff.stop_reason is not a closed stop reason');
    return obj;
  }
  require_(isH(obj.handoff_id), code, `${type}.handoff_id is not H`);
  if (type === 'handoff_ready') return obj;
  require_(isPD(obj.artifact_id), code, `${type}.artifact_id is not a positive decimal string`);
  if (type === 'retention_result') {
    require_(retentionResultValid(obj.state, obj.expires_at, obj.failure_code), code, 'retention_result has no valid state, expires_at and failure_code');
  }
  return obj;
}

// The frame line: RFC 8785 JSON and a newline, at most 1,024 bytes.
export function encodeFrame(obj) {
  const code = 'publication_frame';
  const line = Buffer.concat([jcsAs(checkFrame(obj), code), Buffer.from('\n')]);
  require_(line.length <= FRAME_MAX_BYTES, code, 'the frame passes 1,024 bytes');
  return line;
}

function newlines(data) {
  let count = 0;
  for (const byte of data) if (byte === 0x0a) count += 1;
  return count;
}

// The frame of one line as read from a pipe, its newline included.
export function decodeFrame(line) {
  const code = 'publication_frame';
  require_(line instanceof Uint8Array, code, 'the frame is not bytes');
  require_(line.length <= FRAME_MAX_BYTES, code, 'the frame passes 1,024 bytes');
  require_(line.length > 0 && line[line.length - 1] === 0x0a && newlines(line) === 1, code, 'the frame is not one line that ends with a newline');
  return checkFrame(strictParse(line.subarray(0, line.length - 1), code));
}

// A checked frame as the answer to this execution's retention check: a retention_result bound to
// the handoff and the artifact, whose expires_at agrees with its state against the handoff's frozen
// requested_expires_at, in whole UTC seconds. verified needs an expiry at or after it, and
// rejected with retention_short one before it; checkFrame, which knows no handoff, cannot tell.
export function checkRetentionResult(frame, handoff, artifactId) {
  const code = 'publication_frame';
  require_(
    frame.type === 'retention_result' && frame.handoff_id === handoff.handoff_id && frame.artifact_id === artifactId,
    code,
    'a frame that is not the retention_result of this check',
  );
  const requested = utcMs(handoff.requested_expires_at);
  if (frame.state === 'verified') {
    require_(utcMs(frame.expires_at) >= requested, code, 'a verified retention_result whose expires_at is before requested_expires_at');
  } else if (frame.failure_code === 'retention_short') {
    require_(utcMs(frame.expires_at) < requested, code, 'a retention_short retention_result whose expires_at is not before requested_expires_at');
  }
  return frame;
}

export function closeRetentionValid(state, failureCode) {
  if (inSet(state, ['verified', 'no_reply', 'not_checked'])) return failureCode === null;
  if (state === 'provisional') return inSet(failureCode, PROVISIONAL_CODES);
  if (state === 'rejected') return inSet(failureCode, ['metadata_invalid', 'retention_short']);
  return false;
}

function checkTransferBytes(obj, code) {
  for (const name of ['request_bytes', 'response_header_bytes', 'response_body_bytes']) requireInteger(obj[name], code, name, 0);
}

function checkStartRecord(obj, send, code) {
  require_(obj.host_class === send.host_class, code, `host_class is not ${send.host_class}`);
  require_(obj.method === send.method, code, `method is not ${send.method}`);
  require_(obj.route_template === send.route_template, code, 'route_template is not the route of its send');
  const { reservation } = obj;
  requireMembers(reservation, RECORD_RESERVATION_MEMBERS, code, 'reservation');
  requireExact(reservation.core_units, send.core_units, code, 'reservation.core_units');
  requireExact(reservation.secondary_points, send.secondary_points, code, 'reservation.secondary_points');
  for (const name of ['max_request_bytes', 'max_response_bytes']) requireInteger(reservation[name], code, `reservation.${name}`, 0);
  parseNS(obj.start_ns, 'ns_invalid', 'start_ns');
  requireUtc(obj.started_at, code, 'started_at');
}

function checkEndRecord(obj, code) {
  const { status } = obj;
  require_(isInt(status) && status >= 100 && status <= 599, code, 'status is not an HTTP status');
  checkTransferBytes(obj, code);
  const { rate } = obj;
  if (rate !== null) {
    requireMembers(rate, RECORD_RATE_MEMBERS, code, 'rate');
    require_(isText(rate.resource), code, 'rate.resource is not a resource name');
    for (const name of ['limit', 'remaining', 'used', 'reset']) requireInteger(rate[name], code, `rate.${name}`, 0);
  }
  parseNS(obj.end_ns, 'ns_invalid', 'end_ns');
  requireUtc(obj.ended_at, code, 'ended_at');
}

function checkUncertainRecord(obj, code) {
  require_(inSet(obj.reason, UNCERTAIN_REASONS), code, 'reason is not a closed uncertain reason');
  checkTransferBytes(obj, code);
  parseNS(obj.end_ns, 'ns_invalid', 'end_ns');
  requireUtc(obj.ended_at, code, 'ended_at');
}

function checkHandoffRecord(obj, t0, code) {
  const handoff = checkHandoff(obj.handoff);
  for (const name of ['handoff_id', 'profile_sha256', 'purpose', 'run_id', 'run_attempt']) {
    require_(obj[name] === handoff[name], code, `${name} is not the handoff's`);
  }
  require_(t0 === BigInt(handoff.clock.t0_ns), code, "t0_ns is not the handoff's");
}

function checkNotSentRecord(obj, code) {
  require_(inSet(obj.reason, NOT_SENT_REASONS), code, 'reason is not a closed not_sent reason');
  parseNS(obj.at_ns, 'ns_invalid', 'at_ns');
  requireUtc(obj.at, code, 'at');
}

function checkCloseRecord(obj, code) {
  const keys = sequences(obj.purpose).filter((sequence) => sequence !== P5_SEQUENCE).map(String);
  const { dispositions } = obj;
  requireMembers(dispositions, keys, code, 'dispositions');
  for (const key of keys) require_(inSet(dispositions[key], DISPOSITIONS), code, `dispositions.${key} is not completed, uncertain or not_sent`);
  requireExact(obj.p5_sequence, P5_SEQUENCE, code, 'p5_sequence');
  const { retention } = obj;
  requireMembers(retention, CLOSE_RETENTION_MEMBERS, code, 'retention');
  require_(closeRetentionValid(retention.state, retention.failure_code), code, 'retention has no valid state and failure_code');
  require_(inSet(obj.exit_reason, CLOSE_EXIT_REASONS), code, 'exit_reason is not a closed exit reason');
  parseNS(obj.finish_ns, 'ns_invalid', 'finish_ns');
  requireUtc(obj.finished_at, code, 'finished_at');
}

// One ci-capture-publication record of any kind, with exactly the members of its kind.
export function checkRecord(obj) {
  const code = 'record_invalid';
  require_(isObject(obj) && inSet(own(obj, 'kind'), Object.keys(RECORD_KIND_MEMBERS)), code, 'the record has no known kind');
  const { kind } = obj;
  requireMembers(obj, [...RECORD_COMMON_MEMBERS, ...RECORD_KIND_MEMBERS[kind]], code, `the ${kind} record`);
  requireExact(obj.schema_version, 1, code, 'schema_version');
  require_(inSet(obj.writer, RECORD_WRITERS), code, 'writer is not node or python');
  require_(isPD(obj.run_id), code, 'run_id is not a positive decimal string');
  requireExact(obj.run_attempt, 1, code, 'run_attempt');
  const { purpose } = obj;
  require_(inSet(purpose, PURPOSES), code, 'purpose is not a capture purpose');
  // Both identities come from one handoff, so a record names both or neither.
  if (obj.handoff_id === null) {
    require_(obj.profile_sha256 === null, code, 'profile_sha256 is not null beside a null handoff_id');
  } else {
    require_(isH(obj.handoff_id), code, 'handoff_id is not H or null');
    require_(isH(obj.profile_sha256), code, 'profile_sha256 is not H beside handoff_id');
  }
  const sequence = obj.publication_sequence;
  let send = null;
  let writer;
  if (kind === 'handoff' || kind === 'close') {
    require_(sequence === null && obj.op === null, code, `a ${kind} record has a publication_sequence or op`);
    writer = kind === 'handoff' ? 'python' : 'node';
  } else {
    require_(isInt(sequence) && sequences(purpose).includes(sequence), code, `publication_sequence is not a send of purpose ${purpose}`);
    send = SENDS[sequence];
    require_(obj.op === send.op, code, `op is not ${send.op}`);
    require_(kind !== 'not_sent' || sequence === P5_SEQUENCE, code, "a not_sent record is P5's");
    // The Python process sends P5 and writes its records; the Node main process writes the rest.
    writer = sequence === P5_SEQUENCE ? 'python' : 'node';
  }
  require_(obj.writer === writer, code, `this ${kind} record is the ${writer} process's`);
  const t0 = parseNS(obj.t0_ns, 'ns_invalid', 't0_ns');
  if (kind === 'start') checkStartRecord(obj, send, code);
  else if (kind === 'end') checkEndRecord(obj, code);
  else if (kind === 'uncertain') checkUncertainRecord(obj, code);
  else if (kind === 'handoff') checkHandoffRecord(obj, t0, code);
  else if (kind === 'not_sent') checkNotSentRecord(obj, code);
  else checkCloseRecord(obj, code);
  return obj;
}

function taggedLine(tag, obj, code) {
  return Buffer.concat([Buffer.from(tag), jcsAs(obj, code), Buffer.from('\n')]);
}

function parseTaggedLine(tag, line, code) {
  require_(line instanceof Uint8Array, code, 'the line is not bytes');
  const prefix = Buffer.from(tag + '{');
  require_(Buffer.from(line.subarray(0, prefix.length)).equals(prefix), code, `the line is not ${tag.trim()} and one space before its JSON`);
  require_(line[line.length - 1] === 0x0a && newlines(line) === 1, code, 'the line does not end with its only newline');
  return strictParse(line.subarray(tag.length, line.length - 1), code);
}

// The job-log line of a record: its tag, one space, its RFC 8785 JSON and a newline, at most 4,096 bytes.
export function recordLine(obj) {
  const code = 'record_invalid';
  const line = taggedLine(RECORD_TAG, checkRecord(obj), code);
  require_(line.length <= RECORD_MAX_BYTES, code, 'the record line passes 4,096 bytes');
  return line;
}

export function parseRecordLine(line) {
  const code = 'record_invalid';
  require_(line instanceof Uint8Array, code, 'the record line is not bytes');
  require_(line.length <= RECORD_MAX_BYTES, code, 'the record line passes 4,096 bytes');
  return checkRecord(parseTaggedLine(RECORD_TAG, line, code));
}

// One ci-capture-lifecycle line's object.
export function checkLifecycle(obj) {
  const code = 'lifecycle_invalid';
  requireMembers(obj, LIFECYCLE_MEMBERS, code, 'the lifecycle line');
  requireExact(obj.schema_version, 1, code, 'schema_version');
  require_(inSet(obj.kind, LIFECYCLE_KINDS), code, 'kind is not a lifecycle kind');
  require_(inSet(obj.writer, LIFECYCLE_WRITERS), code, 'writer is not node, watchdog or python');
  parseNS(obj.t0_ns, 'ns_invalid', 't0_ns');
  parseNS(obj.at_ns, 'ns_invalid', 'at_ns');
  requireUtc(obj.at, code, 'at');
  const { pids } = obj;
  require_(Array.isArray(pids) && pids.every((pid) => isInt(pid) && pid > 0), code, 'pids is not a list of positive integers');
  const { kind, writer } = obj;
  require_(inSet(obj.reason, LIFECYCLE_REASONS[kind][writer]), code, `reason is not a reason of a ${kind} line from ${writer}`);
  return obj;
}

// The job-log line of a lifecycle line: its tag, one space, its RFC 8785 JSON and a newline, at
// most 4,096 bytes, so that one write of it is one atomic pipe write beside the other writers.
export function lifecycleLine(obj) {
  const code = 'lifecycle_invalid';
  const line = taggedLine(LIFECYCLE_TAG, checkLifecycle(obj), code);
  require_(line.length <= RECORD_MAX_BYTES, code, 'the lifecycle line passes 4,096 bytes');
  return line;
}

// A pid has at most 7 digits (the kernel's largest pid_max is 4,194,304), so 256 of them and the
// other members of a lifecycle line fit its 4,096 bytes.
export const LIFECYCLE_PIDS_PER_LINE = 256;

// The lifecycle lines of one event with any number of pids: every pid once, in order, in as many
// lines of LIFECYCLE_PIDS_PER_LINE pids as it takes, each with the same members but pids.
export function lifecycleLines(kind, writer, t0Ns, pids, reason, atNs = process.hrtime.bigint(), at = new Date()) {
  const lines = [];
  for (let index = 0; index < pids.length || index === 0; index += LIFECYCLE_PIDS_PER_LINE) {
    lines.push(lifecycleLine(lifecycle(kind, writer, t0Ns, pids.slice(index, index + LIFECYCLE_PIDS_PER_LINE), reason, atNs, at)));
  }
  return lines;
}

export function parseLifecycleLine(line) {
  return checkLifecycle(parseTaggedLine(LIFECYCLE_TAG, line, 'lifecycle_invalid'));
}

// The proof-control file .github/ci-capture-proof.json of a proof branch.
export function checkProofControl(obj) {
  const code = 'proof_control_invalid';
  requireMembers(obj, PROOF_CONTROL_MEMBERS, code, 'the proof-control file');
  requireExact(obj.schema_version, 1, code, 'schema_version');
  require_(inSet(obj.purpose, PROOF_PURPOSES), code, 'purpose is not capture_proof, transport_proof or fixture');
  require_(inSet(obj.control, [null, 'job_timeout']), code, 'control is not null or job_timeout');
  require_(obj.control === null || obj.purpose === 'capture_proof', code, 'control job_timeout needs purpose capture_proof');
  const consumer = obj.consumer_control;
  require_(
    consumer === null || (typeof consumer === 'string' && CONSUMER_CONTROL_PATTERN.test(consumer)),
    code,
    'consumer_control is not null or [a-z0-9_]{1,64}',
  );
  require_(consumer === null || obj.purpose === 'capture_proof', code, 'consumer_control needs purpose capture_proof');
  return obj;
}

// The one-line answer of `ci-reading.py --proof-control <file>` for a file that is present: its
// members, as the reader checked them, and the step timeout that follows from them.
export function checkProofControlAnswer(obj) {
  const code = 'publication_context';
  requireMembers(obj, PROOF_CONTROL_ANSWER_MEMBERS, code, 'the proof-control answer');
  requireExact(obj.schema_version, 1, code, 'schema_version');
  require_(obj.present === true, code, 'the proof-control answer does not name a present file');
  const file = { schema_version: 1, purpose: obj.purpose, control: obj.control, consumer_control: obj.consumer_control };
  try {
    checkProofControl(file);
  } catch (error) {
    if (error instanceof Refusal) throw new Refusal(code, error.reason);
    throw error;
  }
  requireExact(obj.step_minutes, file.control === 'job_timeout' ? STEP_MINUTES_JOB_TIMEOUT : STEP_MINUTES, code, 'step_minutes');
  return file;
}

// The run attempt of a capture job's trusted context: only attempt 1 runs.
export function checkRunAttempt(runAttempt) {
  const attempt = isPD(runAttempt) ? Number(runAttempt) : runAttempt;
  require_(isInt(attempt) && attempt >= 1, 'publication_context', 'run_attempt is not a positive integer');
  require_(attempt === 1, 'rerun_refused', 'a capture runs only at run_attempt 1');
}

// The purpose of a capture job's trusted context, or "no_proof_control", as ci-reading.py's
// cap_purpose_for_context decides it. "no_proof_control" is a push to the proof branch whose
// commit holds no proof-control file: the job exits 0 before setup and sends nothing. A re-run
// attempt refuses with rerun_refused, and every combination outside the purpose table with
// publication_context. Only the emptiness of the capture request counts here; its own parser
// checks its content.
export function purposeForContext(event, refName, defaultBranch, runAttempt, captureMode, captureRequest, proofControl) {
  const code = 'publication_context';
  checkRunAttempt(runAttempt);
  for (const [name, value] of [['event', event], ['ref_name', refName], ['default_branch', defaultBranch]]) {
    require_(isText(value), code, `${name} is not a name`);
  }
  for (const [name, value] of [['capture_mode', captureMode], ['capture_request', captureRequest]]) {
    require_(value === null || value === undefined || typeof value === 'string', code, `${name} is not a string`);
  }
  const mode = captureMode || '';
  const request = captureRequest || '';
  const purpose = proofControl === null || proofControl === undefined ? null : checkProofControl(proofControl).purpose;
  require_(purpose === null || refName !== defaultBranch, code, 'a proof-control file on the default branch');
  if (event === 'workflow_dispatch') {
    if (purpose === null && mode === 'capacity' && request) return 'capture';
    if (purpose === 'capture_proof' && mode === 'capacity' && request) return 'capture_proof';
    throw new Refusal(code, 'a workflow_dispatch outside the capture and capture_proof rows');
  }
  if (event === 'push') {
    require_(refName === PROOF_BRANCH, code, 'a push to a branch other than the proof branch');
    require_(!mode && !request, code, 'a push carries no capture inputs');
    if (purpose === null) return 'no_proof_control';
    require_(purpose === 'transport_proof' || purpose === 'fixture', code, 'a push with purpose capture_proof');
    return purpose;
  }
  throw new Refusal(code, 'an event other than workflow_dispatch and push');
}

// The two backend ids of the runtime token's one Actions.Results:<run>:<job> scope, decoded from
// the JWT payload locally, with no token exchange and no lookup.
export function backendIds(runtimeToken) {
  const code = 'publication_context';
  require_(isText(runtimeToken), code, 'the runtime token is missing');
  const parts = runtimeToken.split('.');
  require_(parts.length === 3 && JWT_PART_PATTERN.test(parts[1]), code, 'the runtime token is not a JWT');
  const payload = strictParse(Buffer.from(parts[1], 'base64url'), code);
  require_(isObject(payload) && typeof own(payload, 'scp') === 'string', code, 'the runtime token has no scp claim');
  const scopes = payload.scp.split(' ').filter((scope) => scope.split(':')[0] === 'Actions.Results');
  require_(scopes.length === 1, code, 'the runtime token has no single Actions.Results scope');
  const fields = scopes[0].split(':');
  require_(fields.length === 3 && fields.slice(1).every((id) => BACKEND_ID_PATTERN.test(id)), code, 'the Actions.Results scope is malformed');
  return { workflow_run_backend_id: fields[1], workflow_job_run_backend_id: fields[2] };
}

function parseUrl(url, code, name) {
  require_(typeof url === 'string', code, `${name} is not a URL`);
  let parsed;
  try {
    parsed = new URL(url);
  } catch {
    throw new Refusal(code, `${name} is not a URL`);
  }
  require_(parsed.protocol === 'https:' && parsed.username === '' && parsed.password === '', code, `${name} is not an https: URL without credentials`);
  return parsed;
}

function bareHost(parsed) {
  return parsed.hostname.toLowerCase().replace(/\.$/, '');
}

// The origin of ACTIONS_RESULTS_URL, the only place the runtime bearer goes.
export function resultsOrigin(resultsUrl) {
  return parseUrl(resultsUrl, 'publication_context', 'ACTIONS_RESULTS_URL').origin;
}

// P1's signed upload URL, which only P2 uses: https:, on a host that is neither the results
// origin's nor api.github.com.
export function checkSignedUploadUrl(url, origin) {
  const code = 'publication_response';
  const parsed = parseUrl(url, code, 'the signed upload URL');
  const host = bareHost(parsed);
  require_(
    parsed.origin !== origin && host !== bareHost(new URL(origin)) && host !== 'api.github.com',
    code,
    'the signed upload URL is on the results origin or api.github.com',
  );
  return parsed.href;
}

// The wire part of each request: its URL, headers and body. A request object shows only its
// publication_sequence, op, host_class, method, route_template and body length; the bearer and the
// signed URL live only here, where no record, log line or error message reads them.
const WIRE = new WeakMap();

function makeRequest(sequence, wire) {
  const send = SENDS[sequence];
  const request = Object.freeze({
    publication_sequence: sequence, op: send.op, host_class: send.host_class, method: send.method,
    route_template: send.route_template, body_length: wire.body.length,
  });
  WIRE.set(request, Object.freeze({ method: send.method, url: wire.url, headers: Object.freeze(wire.headers), body: wire.body }));
  return request;
}

// What a transport sends for a request: {method, url, headers, body}.
export function wireOf(request) {
  const wire = WIRE.get(request);
  require_(wire !== undefined, 'publication_transport', 'not a publication request');
  return wire;
}

// A Twirp call: POST <origin>/twirp/<service>/<method>, the route_template of its send, as the
// pinned ArtifactHttpClient sends it, with the body the pinned JSON client writes (proto field
// names, no default value, int64 values as decimal strings) and JSON.stringify serializes.
function twirp(sequence, origin, bearer, body) {
  return makeRequest(sequence, {
    url: origin + SENDS[sequence].route_template,
    headers: { 'Content-Type': 'application/json', Authorization: `Bearer ${bearer}` },
    body: Buffer.from(JSON.stringify(body), 'utf8'),
  });
}

export function createRequest({ origin, bearer, ids, handoff }) {
  return twirp(1, origin, bearer, {
    workflow_run_backend_id: ids.workflow_run_backend_id,
    workflow_job_run_backend_id: ids.workflow_job_run_backend_id,
    name: handoff.artifact_name,
    expires_at: handoff.requested_expires_at,
    version: 7,
    mime_type: 'application/zip',
  });
}

// One single-shot Put Blob of the closed ZIP: no Authorization, no Expect: 100-continue, no block.
export function uploadRequest({ signedUrl, zip }) {
  return makeRequest(2, {
    url: signedUrl,
    headers: {
      'x-ms-blob-type': 'BlockBlob', 'x-ms-version': BLOB_SERVICE_VERSION, 'Content-Type': 'application/zip',
      'Content-Length': String(zip.length),
    },
    body: zip,
  });
}

export function finalizeRequest({ origin, bearer, ids, handoff }) {
  return twirp(3, origin, bearer, {
    workflow_run_backend_id: ids.workflow_run_backend_id,
    workflow_job_run_backend_id: ids.workflow_job_run_backend_id,
    name: handoff.artifact_name,
    size: String(handoff.zip_length),
    hash: handoff.zip_sha256,
  });
}

export function confirmRequest({ origin, bearer, ids, handoff, artifactId }) {
  return twirp(4, origin, bearer, {
    workflow_run_backend_id: ids.workflow_run_backend_id,
    workflow_job_run_backend_id: ids.workflow_job_run_backend_id,
    name_filter: handoff.artifact_name,
    id_filter: artifactId,
  });
}

// Write one line to a file descriptor in one write call: a line of at most 4,096 bytes is one
// atomic pipe write, so the lines of the processes that share the job log never interleave.
export function writeOut(data, fd = 1) {
  let offset = 0;
  while (offset < data.length) {
    try {
      offset += fs.writeSync(fd, data, offset, data.length - offset);
    } catch (error) {
      if (error.code !== 'EAGAIN') throw error;
    }
  }
}

export function lifecycle(kind, writer, t0Ns, pids, reason, atNs = process.hrtime.bigint(), at = new Date()) {
  return { schema_version: 1, kind, writer, t0_ns: t0Ns.toString(), at_ns: atNs.toString(), at: utcAt(at), pids, reason };
}

export function writeLifecycle(obj) {
  writeOut(lifecycleLine(obj));
}

export function writeRecord(obj) {
  writeOut(recordLine(obj));
}

// The members that every record of one Node execution shares.
export function recordBase({ runId, purpose, handoff, t0Ns }) {
  return {
    schema_version: 1, writer: 'node', run_id: runId, run_attempt: 1, purpose,
    handoff_id: handoff ? handoff.handoff_id : null, profile_sha256: handoff ? handoff.profile_sha256 : null, t0_ns: t0Ns.toString(),
  };
}

function sendRecord(base, kind, request, fields) {
  return { ...base, kind, publication_sequence: request.publication_sequence, op: request.op, ...fields };
}

export function uncertainRecord(base, request, reason, bytes, endNs = process.hrtime.bigint()) {
  return sendRecord(base, 'uncertain', request, {
    reason, request_bytes: bytes.request_bytes, response_header_bytes: bytes.response_header_bytes,
    response_body_bytes: bytes.response_body_bytes, end_ns: endNs.toString(), ended_at: utcAt(),
  });
}

export function closeRecord(base, { dispositions, retention, exitReason, finishNs = process.hrtime.bigint() }) {
  const keys = sequences(base.purpose).filter((sequence) => sequence !== P5_SEQUENCE).map(String);
  return {
    ...base, kind: 'close', publication_sequence: null, op: null,
    dispositions: Object.fromEntries(keys.map((key) => [key, dispositions[key] ?? 'not_sent'])),
    p5_sequence: P5_SEQUENCE, retention, exit_reason: exitReason, finish_ns: finishNs.toString(), finished_at: utcAt(),
  };
}

const TRANSFER = ['request_bytes', 'response_header_bytes', 'response_body_bytes'];
const NO_TRANSFER = { request_bytes: 0, response_header_bytes: 0, response_body_bytes: 0 };

// The transport interface. publish() calls transport(request, limits) once for each send, after
// its start record. request is the frozen descriptor of makeRequest; wireOf(request) gives its URL,
// headers and body, which hold the bearer or the signed URL, so they stay in the private WIRE map.
// limits is a frozen {max_request_bytes, max_response_bytes, deadline_ns}: the send's sealed
// reservation from the checked handoff, whose JSON integers bound the request body it sends and
// the response's headers and body together, and the handoff's clock.deadline_ns, the canonical
// decimal string of the absolute publication deadline on the CLOCK_MONOTONIC of
// process.hrtime.bigint(), by which it ends the send. The transport enforces both while the send
// is on the wire; publish() refuses an answer whose counters pass them.
//
// It resolves to {outcome: "response", status, request_bytes, response_header_bytes,
// response_body_bytes, body} or {outcome: "uncertain", reason, the same byte counts}.
// request_bytes is the body bytes it sent. Any other answer, or a rejection, is an uncertain send
// of reason transport.
function transportAnswer(answer) {
  if (isObject(answer) && TRANSFER.every((name) => isInt(answer[name]) && answer[name] >= 0)) {
    if (answer.outcome === 'uncertain' && UNCERTAIN_REASONS.includes(answer.reason)) return answer;
    if (
      answer.outcome === 'response' && isInt(answer.status) && answer.status >= 100 && answer.status <= 599
      && answer.body instanceof Uint8Array && answer.body.length === answer.response_body_bytes
    ) return answer;
  }
  return { outcome: 'uncertain', reason: 'transport', ...NO_TRANSFER };
}

function facts(parsers, op, response, members, name) {
  const code = 'publication_response';
  let value;
  try {
    value = parsers[op]({ status: response.status, body: Buffer.from(response.body) });
  } catch {
    throw new Refusal(code, `the ${name} answer is malformed`);
  }
  requireMembers(value, members, code, `the ${name} answer`);
  return value;
}

const ARTIFACT_MEMBERS = ['workflow_run_backend_id', 'workflow_job_run_backend_id', 'database_id', 'name', 'size', 'digest'];

// Send P1 to P4 serially, each on its unconsumed reservation, before the deadline and within its
// byte bounds, and return P3's artifact_id after P4 confirms the artifact. A send whose answer
// reports more request bytes than its reservation's max_request_bytes, or response header and body
// bytes together past its max_response_bytes, keeps its end record with those paid counters and
// stops the publication before the next send.
//
// context: handoff, zip (the bytes hashed against the handoff), origin, bearer, ids, transport,
// parsers ({create, finalize, confirm}: each reads one raw response into the facts below), base
// (the record members of this execution), dispositions (filled in by sequence) and inFlight (set
// while a send is on the wire, so a caller that must stop at once can record it uncertain).
// The facts: create {ok, signed_upload_url}; finalize {ok, artifact_id}; confirm {artifacts: [{
// workflow_run_backend_id, workflow_job_run_backend_id, database_id, name, size, digest}]}, with
// artifact_id, database_id and size decimal strings as the pinned JSON client reads int64 values.
export async function publish(context) {
  const { handoff, zip, origin, bearer, ids, transport, parsers, base, dispositions } = context;
  require_(typeof transport === 'function', 'publication_transport', 'no transport is given for the publication sends');
  for (const op of ['create', 'finalize', 'confirm']) {
    require_(isObject(parsers) && typeof parsers[op] === 'function', 'publication_response', `no response parser is given for ${op}`);
  }
  const deadline = BigInt(handoff.clock.deadline_ns);
  const consumed = new Set();

  async function send(request, expectedStatus) {
    const sequence = request.publication_sequence;
    const reservation = handoff.reservations.find((item) => item.publication_sequence === sequence);
    require_(reservation !== undefined && !consumed.has(sequence), 'publication_handoff', `send ${sequence} has no unconsumed reservation`);
    require_(process.hrtime.bigint() < deadline, 'publication_deadline', `the publication deadline passed before send ${sequence}`);
    require_(request.body_length <= reservation.max_request_bytes, 'publication_handoff', `send ${sequence} passes its reserved request bytes`);
    consumed.add(sequence);
    writeRecord(sendRecord(base, 'start', request, {
      host_class: request.host_class, method: request.method, route_template: request.route_template,
      reservation: {
        core_units: reservation.core_units, secondary_points: reservation.secondary_points,
        max_request_bytes: reservation.max_request_bytes, max_response_bytes: reservation.max_response_bytes,
      },
      start_ns: process.hrtime.bigint().toString(), started_at: utcAt(),
    }));
    context.inFlight = request;
    const limits = Object.freeze({
      max_request_bytes: reservation.max_request_bytes, max_response_bytes: reservation.max_response_bytes,
      deadline_ns: handoff.clock.deadline_ns,
    });
    let answer;
    try {
      answer = transportAnswer(await transport(request, limits));
    } catch {
      answer = transportAnswer(null);
    }
    context.inFlight = null;
    if (answer.outcome === 'uncertain') {
      writeRecord(uncertainRecord(base, request, answer.reason, answer));
      dispositions[sequence] = 'uncertain';
      throw new Refusal('publication_transport', `send ${sequence} ended uncertain`);
    }
    writeRecord(sendRecord(base, 'end', request, {
      status: answer.status, request_bytes: answer.request_bytes, response_header_bytes: answer.response_header_bytes,
      response_body_bytes: answer.response_body_bytes, rate: null, end_ns: process.hrtime.bigint().toString(), ended_at: utcAt(),
    }));
    dispositions[sequence] = 'completed';
    require_(answer.request_bytes <= reservation.max_request_bytes, 'publication_transport', `send ${sequence} sent past its reserved request bytes`);
    require_(
      answer.response_header_bytes + answer.response_body_bytes <= reservation.max_response_bytes,
      'publication_response',
      `send ${sequence} answered past its reserved response bytes`,
    );
    require_(answer.status === expectedStatus, 'publication_refused', `send ${sequence} answered a status other than ${expectedStatus}`);
    return answer;
  }

  const created = facts(parsers, 'create', await send(createRequest({ origin, bearer, ids, handoff }), 200), ['ok', 'signed_upload_url'], 'CreateArtifact');
  require_(created.ok === true, 'publication_refused', 'CreateArtifact did not answer ok');
  const signedUrl = checkSignedUploadUrl(created.signed_upload_url, origin);
  const uploaded = await send(uploadRequest({ signedUrl, zip }), 201);
  require_(uploaded.request_bytes === zip.length, 'publication_upload_incomplete', 'P2 uploaded other than the ZIP length');
  const finalized = facts(parsers, 'finalize', await send(finalizeRequest({ origin, bearer, ids, handoff }), 200), ['ok', 'artifact_id'], 'FinalizeArtifact');
  require_(finalized.ok === true, 'publication_refused', 'FinalizeArtifact did not answer ok');
  require_(isPD(finalized.artifact_id), 'publication_response', 'FinalizeArtifact answered no positive artifact_id');
  const artifactId = finalized.artifact_id;
  const listed = facts(parsers, 'confirm', await send(confirmRequest({ origin, bearer, ids, handoff, artifactId }), 200), ['artifacts'], 'ListArtifacts');
  const code = 'publication_confirmation';
  require_(Array.isArray(listed.artifacts) && listed.artifacts.length === 1, code, 'ListArtifacts did not list exactly one artifact');
  const [artifact] = listed.artifacts;
  requireMembers(artifact, ARTIFACT_MEMBERS, code, 'the listed artifact');
  const expected = {
    workflow_run_backend_id: ids.workflow_run_backend_id, workflow_job_run_backend_id: ids.workflow_job_run_backend_id,
    database_id: artifactId, name: handoff.artifact_name, size: String(handoff.zip_length), digest: handoff.zip_sha256,
  };
  for (const name of ARTIFACT_MEMBERS) require_(artifact[name] === expected[name], code, `the listed artifact's ${name} differs`);
  return artifactId;
}

// The state, parent, process group, session and start time of one process, from /proc/<pid>/stat,
// or null when it has no entry. The start time is a decimal string of clock ticks since boot; it
// tells a process from a later one that reuses its pid.
export function procStat(pid) {
  let data;
  try {
    data = fs.readFileSync(`/proc/${pid}/stat`, 'latin1');
  } catch {
    return null;
  }
  const fields = data.slice(data.lastIndexOf(')') + 2).split(' ');
  if (fields.length < 20 || !isNS(fields[19])) return null;
  return { state: fields[0], ppid: Number(fields[1]), pgrp: Number(fields[2]), session: Number(fields[3]), starttime: fields[19] };
}

// One line at a time from a stream, each at most max bytes with its newline. next() resolves to
// {line}, then {end: true} when the stream ends, or {error} for a line past its bound or a stream
// that ends inside a line; nothing follows an error.
export class LineReader {
  constructor(stream, max) {
    this.max = max;
    this.buffer = Buffer.alloc(0);
    this.queue = [];
    this.waiters = [];
    this.done = false;
    stream.on('data', (chunk) => this.data(chunk));
    stream.on('end', () => this.end());
    stream.on('close', () => this.end());
    stream.on('error', () => this.end());
  }

  data(chunk) {
    if (this.done) return;
    this.buffer = Buffer.concat([this.buffer, chunk]);
    for (let at = this.buffer.indexOf(0x0a); at !== -1; at = this.buffer.indexOf(0x0a)) {
      const line = this.buffer.subarray(0, at + 1);
      this.buffer = this.buffer.subarray(at + 1);
      if (line.length > this.max) return this.fail(`a line passes ${this.max} bytes`);
      this.push({ line });
    }
    if (this.buffer.length >= this.max) this.fail(`a line passes ${this.max} bytes`);
  }

  end() {
    if (this.done) return;
    this.done = true;
    if (this.buffer.length) this.push({ error: 'the pipe ended inside a line' });
    else this.push({ end: true });
  }

  fail(reason) {
    this.done = true;
    this.push({ error: reason });
  }

  push(item) {
    const waiter = this.waiters.shift();
    if (waiter) waiter(item);
    else this.queue.push(item);
  }

  next() {
    if (this.queue.length) return Promise.resolve(this.queue.shift());
    return new Promise((resolve) => this.waiters.push(resolve));
  }
}
