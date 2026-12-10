// The capture phase's watchdog: a separate Node process, in its own session, that the action's
// main process (publish.mjs) starts before anything else and talks to over one private pipe on
// fd 3.
//
// It reads its one-line start message: T0, the TERM and KILL deadlines as absolute values on the
// monotonic clock T0 came from, the lifecycle marker, the main process's pid and start time, and
// the mode, always enabled. It confirms with watchdog_ready on the pipe and in the job log. Its
// targets are the main process, the Python process group that the main process registers, and
// every other process whose environment holds CI_CAPTURE_LIFECYCLE=<marker>; a registered pid is
// signalled only while /proc still shows the start time it registered with. The group stays a
// target after its leader is reaped while a process seen in it before still shows it, with its
// start time (GroupContinuity); once none does, its id may name another group, and the watchdog
// never signals that id again. At the TERM deadline it sends SIGTERM to each target and at the KILL
// deadline SIGKILL to each that remains, unless the main process switched it to disabled after a
// validated job_timeout proof control. When the pipe ends (the main process exited or died) it
// does the same at once in either mode: TERM, then KILL after a short grace, which in enabled
// mode never passes the KILL deadline, and it ends when no target remains or 15 seconds after the
// pipe ended. It writes a ci-capture-lifecycle line for its start, each TERM and KILL with their
// pids, and its exit, and does no other work, so a blocked main loop of either main process cannot
// delay it.

import fs from 'node:fs';
import net from 'node:net';
import { pathToFileURL } from 'node:url';
import {
  LineReader, Refusal, isInt, isNS, isObject, jcs, lifecycle, lifecycleLines, parseNS, procStat, requireMembers, strictParse,
  writeLifecycle, writeOut,
} from './send.mjs';

export const START_MEMBERS = ['schema_version', 'type', 't0_ns', 'term_ns', 'kill_ns', 'marker', 'main_pid', 'main_starttime', 'mode'];
const REGISTER_MEMBERS = ['schema_version', 'type', 'pid', 'starttime'];
const MARKER_PATTERN = /^[0-9a-f]{32}$/;
const MESSAGE_MAX_BYTES = 1_024;

function require_(condition, reason) {
  if (!condition) throw new Refusal('start_invalid', reason);
}

// The start message's object, checked; its *_ns members are canonical decimal strings.
export function checkStartMessage(obj) {
  const code = 'start_invalid';
  requireMembers(obj, START_MEMBERS, code, 'the start message');
  require_(isInt(obj.schema_version) && obj.schema_version === 1, 'schema_version is not the integer 1');
  require_(obj.type === 'start', 'type is not start');
  const t0 = parseNS(obj.t0_ns, code, 't0_ns');
  const term = parseNS(obj.term_ns, code, 'term_ns');
  const kill = parseNS(obj.kill_ns, code, 'kill_ns');
  require_(t0 < term && term <= kill, 'term_ns is not after t0_ns, or kill_ns is before term_ns');
  require_(typeof obj.marker === 'string' && MARKER_PATTERN.test(obj.marker), 'marker is not 32 lowercase hexadecimal digits');
  require_(isInt(obj.main_pid) && obj.main_pid > 0, 'main_pid is not a positive integer');
  parseNS(obj.main_starttime, code, 'main_starttime');
  require_(obj.mode === 'enabled', 'mode is not enabled');
  return { t0, term, kill, marker: obj.marker, mainPid: obj.main_pid, mainStarttime: obj.main_starttime };
}

export function parseStartMessage(data) {
  return checkStartMessage(strictParse(data, 'start_invalid'));
}

function live(stat) {
  return stat !== null && stat.state !== 'Z' && stat.state !== 'X';
}

function signal(pid, name) {
  try {
    process.kill(pid, name);
  } catch {
    // The process ended between the read of its /proc entry and the signal.
  }
}

// Each live process other than this one whose environment holds the marker, with its start time.
function marked(marker) {
  const needle = `\0CI_CAPTURE_LIFECYCLE=${marker}\0`;
  const found = [];
  let names;
  try {
    names = fs.readdirSync('/proc');
  } catch {
    return found;
  }
  for (const name of names) {
    if (!/^[1-9][0-9]*$/.test(name) || Number(name) === process.pid) continue;
    let environ;
    try {
      environ = fs.readFileSync(`/proc/${name}/environ`, 'latin1');
    } catch {
      continue;
    }
    if (!`\0${environ}\0`.includes(needle)) continue;
    const stat = procStat(name);
    if (live(stat)) found.push({ pid: Number(name), starttime: stat.starttime });
  }
  return found;
}

// The processes of /proc, as GroupContinuity reads them.
const PROC = Object.freeze({
  pids() {
    try {
      return fs.readdirSync('/proc').filter((name) => /^[1-9][0-9]*$/.test(name)).map(Number);
    } catch {
      return [];
    }
  },
  stat: procStat,
});

// The process group that the main process registers, the Python process's, followed past the end
// of its leader. No process group id is reused while any process, a zombie included, still holds
// it as its group, so the id names the registered group only while a process seen in that group
// before is still in it with the start time it was seen with. Each refresh shows the group's
// present members and records them as the next refresh's evidence. When no recorded process
// remains, the id may already name another group, which may even have lost its own leader: the
// tracker then holds no group, and nothing registers one again. proc is a reader of pids() and
// stat(pid), /proc by default.
export class GroupContinuity {
  constructor(proc = PROC) {
    this.proc = proc;
    this.state = 'none';
    this.pgid = null;
    this.session = null;
    this.seen = new Map();
  }

  // Hold the group that pid leads, when /proc shows it with starttime as the leader of its own
  // group. Only the first registration counts, held or refused.
  register(pid, starttime) {
    if (this.state !== 'none') return false;
    const stat = this.proc.stat(pid);
    if (stat === null || stat.starttime !== starttime || stat.pgrp !== pid) {
      this.state = 'lost';
      return false;
    }
    this.state = 'held';
    this.pgid = pid;
    this.session = stat.session;
    this.seen = new Map([[pid, starttime]]);
    return true;
  }

  // The group's present members, each {pid, starttime, live}, while one of them is a process the
  // last refresh or the registration saw in it; otherwise null, from then on.
  refresh() {
    if (this.state !== 'held') return null;
    const members = [];
    let same = false;
    for (const pid of this.proc.pids()) {
      const stat = this.proc.stat(pid);
      if (stat === null || stat.pgrp !== this.pgid || stat.session !== this.session) continue;
      if (this.seen.get(pid) === stat.starttime) same = true;
      members.push({ pid, starttime: stat.starttime, live: live(stat) });
    }
    if (!same) {
      this.state = 'lost';
      this.seen.clear();
      return null;
    }
    this.seen = new Map(members.map((member) => [member.pid, member.starttime]));
    return members;
  }
}

export async function runWatchdog({ silent = false, fd = 3, graceMs = 2_000, boundMs = 15_000, refreshMs = 250 } = {}) {
  const startedNs = process.hrtime.bigint();
  const pipe = new net.Socket({ fd, readable: true, writable: true });
  pipe.on('error', () => {});
  const reader = new LineReader(pipe, MESSAGE_MAX_BYTES);
  // Until a valid start message names T0, the exit line of a refused start carries this
  // process's own first clock reading in its place.
  let t0 = startedNs;

  function exit(reason, status) {
    writeLifecycle(lifecycle('exit', 'watchdog', t0, [process.pid], reason));
    process.exit(status);
  }

  let start;
  try {
    const first = await reader.next();
    require_(first.line !== undefined, 'the pipe ended before a start message');
    start = parseStartMessage(first.line.subarray(0, first.line.length - 1));
    const main = procStat(start.mainPid);
    require_(start.mainPid === process.ppid && main !== null && main.starttime === start.mainStarttime, 'main_pid is not this process\'s parent');
  } catch (error) {
    if (!(error instanceof Refusal)) throw error;
    exit('start_invalid', 2);
  }
  t0 = start.t0;
  const main = { pid: start.mainPid, starttime: start.mainStarttime };
  // The registered group, refreshed every refreshMs so that a member it shows is evidence of the
  // group after its leader is reaped.
  const group = new GroupContinuity();
  let deadlines = true;
  let pipeEnded = false;
  const timers = [];

  // Signal every target once; return the pids signalled.
  function sweep(name, kind, reason) {
    const pids = [];
    const stat = procStat(main.pid);
    if (live(stat) && stat.starttime === main.starttime) {
      signal(main.pid, name);
      pids.push(main.pid);
    }
    const members = group.refresh();
    if (members !== null) {
      signal(-group.pgid, name);
      for (const member of members) if (member.live && !pids.includes(member.pid)) pids.push(member.pid);
    }
    for (const target of marked(start.marker)) {
      if (pids.includes(target.pid)) continue;
      const stat = procStat(target.pid);
      if (live(stat) && stat.starttime === target.starttime) {
        signal(target.pid, name);
        pids.push(target.pid);
      }
    }
    // Each line is one atomic write of at most 4,096 bytes, however many processes were signalled.
    if (pids.length) for (const line of lifecycleLines(kind, 'watchdog', t0, pids, reason)) writeOut(line);
    return pids;
  }

  function remaining() {
    const stat = procStat(main.pid);
    if (live(stat) && stat.starttime === main.starttime) return true;
    if (group.refresh()?.some((member) => member.live)) return true;
    return marked(start.marker).length > 0;
  }

  // Run fn once the monotonic clock reaches atNs; a timer that fires early is set again.
  function at(atNs, fn) {
    const tick = () => {
      const now = process.hrtime.bigint();
      if (now >= atNs) return fn();
      const ms = Number((atNs - now + 999_999n) / 1_000_000n);
      timers.push(setTimeout(tick, Math.min(ms, 2 ** 31 - 1)));
    };
    tick();
  }

  function stopDeadlines() {
    for (const timer of timers) clearTimeout(timer);
    timers.length = 0;
  }

  function onPipeEnd() {
    if (pipeEnded) return;
    pipeEnded = true;
    stopDeadlines();
    const endedNs = process.hrtime.bigint();
    sweep('SIGTERM', 'term', 'pipe_end');
    // KILL follows a short grace after the pipe end. In enabled mode it never comes later than the
    // KILL deadline: a pipe end just before that deadline does not postpone it.
    let killNs = endedNs + BigInt(graceMs) * 1_000_000n;
    let killReason = 'pipe_end';
    if (deadlines && start.kill < killNs) {
      killNs = start.kill;
      if (start.kill > endedNs) killReason = 'deadline';
    }
    at(killNs, () => sweep('SIGKILL', 'kill', killReason));
    const poll = () => {
      if (!remaining()) return exit('no_process', 0);
      if (process.hrtime.bigint() - endedNs >= BigInt(boundMs) * 1_000_000n) return exit('bound', 0);
      return setTimeout(poll, 100);
    };
    poll();
  }

  function onMessage(line) {
    let message;
    try {
      message = strictParse(line.subarray(0, line.length - 1), 'message_invalid');
    } catch {
      return;
    }
    if (!isObject(message) || message.schema_version !== 1) return;
    if (message.type === 'disable' && Object.keys(message).length === 2) {
      deadlines = false;
      stopDeadlines();
    } else if (message.type === 'register') {
      try {
        requireMembers(message, REGISTER_MEMBERS, 'message_invalid', 'the register message');
      } catch {
        return;
      }
      if (!isInt(message.pid) || message.pid <= 0 || !isNS(message.starttime) || !group.register(message.pid, message.starttime)) return;
      group.refresh();
      const refresher = setInterval(() => {
        if (group.refresh() === null) clearInterval(refresher);
      }, refreshMs);
      refresher.unref();
    }
  }

  if (!silent) {
    writeLifecycle(lifecycle('watchdog_ready', 'watchdog', t0, [process.pid], null));
    pipe.write(Buffer.concat([jcs({ schema_version: 1, type: 'watchdog_ready', pid: process.pid }), Buffer.from('\n')]));
  }
  at(start.term, () => sweep('SIGTERM', 'term', 'deadline'));
  at(start.kill, () => sweep('SIGKILL', 'kill', 'deadline'));
  for (;;) {
    const item = await reader.next();
    if (item.line === undefined) break;
    onMessage(item.line);
  }
  onPipeEnd();
}

if (process.argv[1] !== undefined && import.meta.url === pathToFileURL(process.argv[1]).href) {
  runWatchdog();
}
