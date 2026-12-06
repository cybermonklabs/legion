#!/usr/bin/env python3
"""The stand-in GitHub and the fake clock of .github/scripts/wait-in-place.test.sh.

    python3 .github/scripts/wait-in-place-stand-in.py <case dir>
    python3 .github/scripts/wait-in-place-stand-in.py --launch <case dir> <command>...
    python3 .github/scripts/wait-in-place-stand-in.py --report-consumer <tree> <case dir>
        <source case dir> <shard|fallback> <variant>

Without a mode, one process per case. It reads <case dir>/scenario, binds two listeners on
127.0.0.1 port 0 (the HTTP one, which gh and curl reach as GitHub through HTTP_PROXY, and the
clock's), writes their ports to <case dir>/http-port and <case dir>/clock-port, and serves until
it is killed.

--launch is the step parent that the harness's launcher execs: it writes its session to <case
dir>/sid and says HELLO with it to the case's clock, runs the command into <case dir>/stdout and
stderr, and the moment the command returns writes request-snapshot.json and pids-alive (the state
and sockets of each process the wrappers logged to <case dir>/pids) and exit-at; it then stops the
clock and writes survivors (the processes of its session still alive) and status.

--report-consumer builds a report row's case from <source case dir>, the case of a real wait that
printed the marker. It writes the completed consumer job that ran that wait into <case dir>
(jobs.json, consumer-annotations.json, consumer-log, and lines appended to its scenario), makes the
variant's edit in <tree>, a copy of .github, and prints the consumer's name.

The fake clock
--------------
Fake time is the scenario's `entry` (second 0 of every row) plus what the clock has advanced. It
advances only by jumps, and only while the case's processes all wait for it: the clock never waits
in real time for a fake second. <case dir>/now holds `<fake epoch> <real epoch> <rate>`: with rate
0 the time is the fake epoch, with rate 1 it is that plus the real seconds since the real epoch
(below, a held connection). The harness's `date` reads it there.

What the processes of the case wait for, each a timer of the clock at a fake time:
  - an answer of this stand-in, which an HTTP request's rule charges seconds for (its cost);
  - a `sleep`, a `timeout` cap and its kill-after, and a stand-in classifier's delay, which the
    harness's shims ask for over the clock's port (the protocol below).
The clock jumps to its earliest timer once the case is quiescent: every thread of every process in
the case's session (the session that the harness's launcher names with HELLO) sleeps in the
kernel, six reads of /proc 8 ms apart see the same threads in the same states and no process that
/proc listed gone before its record was read (a child that starts and ends inside one read leaves
its waiting parent asleep at every read), no HTTP request is between its connection and the moment
its handler waits on a timer (or its client has read and closed the answer), no connection waits
in either listener's queue, nothing reached the clock
meanwhile, every timer that fired has been acknowledged by its owner, and no byte is in flight on
the stand-in's loopback ports. Then it fires the timers due at that time, by class: answers first,
then caps, then kill-afters, then sleeps, each class once the case is quiescent again; so an answer
due at a cap's own time is read, and a call that a cap ends is ended before a sleep due then wakes
its caller. Concurrent calls each wait for their own timer, so their fake times overlap and do not
add up.

Why the last two conditions. A message the clock sent, or one a process sent to it, can sit in the
kernel between the two sockets while every process of the case sleeps: Linux hands loopback TCP to
its network softirq, which a loaded machine defers to ksoftirqd for milliseconds, so the receiver
has not been woken yet. A jump in that moment passes a consequence that was already decided: a
`timeout` whose cap fired but whose kill-after has not reached the clock yet was moved past its own
kill-after to the next sleep (CI job 145814129712, the self-test of the kill-after). So:
  - a timer that fired holds the clock until its connection acknowledges it, by sending any
    command (a `timeout` registers its kill-after, or says DONE) or by closing (a `sleep` and a
    stand-in classifier exit once they read FIRED);
  - a socket of the stand-in's two ports that /proc/net/tcp shows with bytes queued in either
    direction, or with a handshake or a FIN not yet acknowledged, holds it too. gVisor's netstack
    delivers loopback bytes at once and reports no queues there, so on gVisor only the first
    holds; the self-test probes whether this kernel reports them.

A connection held open (`cost=hold`) runs the clock in real time instead (rate 1) until its
client closes it: no answer and no header is sent, and timers fire as the real seconds reach them.
Row S41 (a) holds the poll at the wait limit so that the real `timeout` ends it.

Each answer is made from the scenario as it stands at the request's start; it is sent at start +
cost.

The clock's protocol: a client connects to the clock's port and writes one line per command; each
command is answered at once by `OK <id>` (or `ERR <why>`), and a timer's firing later by
`FIRED <id>` on the same connection. A timer dies with its connection. A FIRED holds the clock
until the connection sends its next command or closes (above).
  HELLO <session id>     the case's session, whose processes the clock reads in /proc
  SLEEP <duration>...    a sleep's timer (GNU sleep's durations, summed; `infinity` never fires)
  CAP <duration>         a timeout's cap
  KILLAFTER <duration>   a timeout's kill-after
  ANSWER <duration>      an answer's delay (a stand-in classifier)
  DONE                   the connection has acted on the timer that fired, and keeps its connection
  STOP                   the case is over: the clock no longer advances
<case dir>/clock-log gets one JSON line per timer set, fired or dropped.

The scenario
------------
One directive a line, words split as a shell splits them; a line starting with `#` is a comment. A
directive takes the options its line below shows and no other word: any other stops the stand-in,
naming the line. A time T is fake seconds from entry (a float, negative before it); `>T` means
strictly after T.
  entry <epoch>            second 0 (default 1796464800, 2026-12-05T10:00:00Z)
  repo <owner/name>        default cybermonklabs/legion
  run <run id>
  job <key> <id> <name> [fixture=<file>[@<job id>]] [listed=T|>T|never] [end=T|start=T]
      A job of the run's list, in directive order. Its record is the fixture's job (a job object,
      or the job of that id in a list), else a bare one; id, name and run_id are set. end= or
      start= moves every time of the record and its steps by one offset, so completed_at (or
      started_at) falls at T; a record without that time refuses it. listed= is when the list
      starts to hold it (default: always).
  set <key> <T> <field>=<value>...
      From T the record holds these fields. A field ending in _at takes T (or null, or an ISO
      time); any other takes a JSON value, or else the word as a string.
  step <key> <T> <step name> <field>=<value>...
      From T the step of that name holds these fields (a step not there yet is added, pending);
      `remove=true` takes the step out of the record instead.
  filler <file> [exclude=<regex>] [count=<n>]
      Adds the jobs of a jobs fixture whose name does not match the regex, at most n of them.
  artifact <id> <name> <T> [visible=T] [expired=true] [zip=<file>] [fixture=<file>]
      An artifact of the run created at T and listed from visible= (default T); fixture= takes
      the rest of its record from that artifact list. zip= is the bytes its download serves.
  annotations <job key|id> <file>  the check run's annotations
  log <job key|id> <file>|404      the job's log, or a log GitHub has lost (its blob answers 404)
  rule <route> [job=<key|id>] [page=<n>] [call=<n>] [from=T] [until=T] [name=<artifact name>]
       [cost=<seconds>|never|hold] [status=<code>] [ratelimit]
      How a request of that route is answered, the first rule that matches it deciding: call= is
      the n-th request of that route, counted for the rule's job= where it names one, else for
      its page= where it names one, else over the route; from= and until= bound its start. cost=
      delays the answer (never: no answer, ever). status= answers that status: with `ratelimit`, a
      403 or 429 carries x-ratelimit-remaining: 0, its reset a minute off, and Retry-After: 60.
      Routes: list, job, artifacts, artifact, zip, blob, annotations, logs, logblob, rate_limit.
  response <method> <path> <file> [status=<code>]
      A route needed by the real reporter/verdict. The file is read afresh on each request;
      bodies are not verdicts or precomputed classifier answers. A request body is recorded.
      For zip downloads use rule route `blob` to delay the redirected byte response.

What it serves (GitHub's REST answers, for the scenario's repo and run):
  GET /repos/<repo>/actions/runs/<run>/jobs (and /attempts/<n>/jobs): the jobs listed at the
      start, per_page (default 30, at most 100) to a page, page= the page, with total_count and
      GitHub's Link header.
  GET /repos/<repo>/actions/jobs/<id>: the job's record with a weak ETag (W/"<sha256 of the
      body>"). If-None-Match naming that ETag, weak or strong, answers 304 with the strong form and
      no body, as headers-144345983672-200-and-304.txt shows GitHub does; any other request is
      answered 200.
  GET /repos/<repo>/actions/runs/<run>/artifacts: the artifacts visible at the start, name=
      filtering, per_page and page as above.
  GET /repos/<repo>/actions/artifacts/<id>, and its /zip, which redirects to the bytes at
      /_blob/<id> (route blob, with Range).
  GET /repos/<repo>/check-runs/<id>/annotations and /actions/jobs/<id>/logs (which redirects to
      the log's blob at /_log/<id>, route logblob, as GitHub's does).
  GET /rate_limit.
Any other GET, a GET of another repo or run, and a POST that no `response` names answer 404; any
other method, 501 (http.server's answer to a method it has no handler for).

<case dir>/requests gets JSON lines: at each request's start {"seq", "event": "start", "t" (fake
seconds from entry), "method", "path", "route", "job", "page", "name", "inm" (its If-None-Match),
"auth" (whether it carried an Authorization header)}, or for a `response` route {"seq", "event":
"start", "t", "method", "path", "route": "response", "request_body"}; at its answer {"seq",
"event": "end", "t", "status", "etag"}, and when its client closes it unanswered {"seq", "event":
"closed", "t"}. The body of each 200 of the list and job routes is kept in
<case dir>/bodies/<seq>.json.
"""
import calendar
import copy
import hashlib
import heapq
import http.server
import itertools
import json
import math
import os
import re
import select
import selectors
import shlex
import socket
import socketserver
import subprocess
import sys
import threading
import time
import urllib.parse


def stat_fields(stat):
    """The fields of a /proc/<pid>/stat text after the command's name: state, ppid, pgrp, session..."""
    return stat[stat.rindex(")") + 2:].split()


def read_stat(path):
    """Read proc stat as text, replacing invalid UTF-8 with U+FFFD.

    A command's name is any 16 bytes. The fields after it are ASCII.
    """
    with open(path, "rb") as handle:
        return handle.read().decode(errors="replace")


def snapshot_requests(case):
    """Freeze the cleanup verdict on return, before session cleanup or a server's EOF observer.

    A zombie is not a running request, but a live process or any socket descriptor fails.
    The records are never revised when a server thread later notices EOF.
    """
    records = []
    log = os.path.join(case, "pids")
    if os.path.exists(log):
        with open(log) as handle:
            lines = handle.read().splitlines()
        for line in lines:
            pid, _, command = line.partition(" ")
            state, sockets = None, []
            try:
                state = stat_fields(read_stat(f"/proc/{pid}/stat"))[0]
                for fd in os.listdir(f"/proc/{pid}/fd"):
                    try:
                        target = os.readlink(f"/proc/{pid}/fd/{fd}")
                    except OSError:  # FileNotFoundError, or gVisor's ProcessLookupError
                        continue
                    if target.startswith("socket:"):
                        sockets.append(target)
            except OSError:
                pass
            records.append({"pid": int(pid), "command": command, "state": state, "sockets": sockets})
    with open(os.path.join(case, "request-snapshot.json"), "w") as handle:
        json.dump(records, handle)
    with open(os.path.join(case, "pids-alive"), "w") as handle:
        for record in records:
            if record["state"] not in (None, "Z") or record["sockets"]:
                handle.write(f'{record["pid"]} {record["command"]} state={record["state"]} sockets={record["sockets"]}\n')


def launch_case(case, command):
    """Act as the runner's step parent and take the request snapshot in this same process."""
    sid = os.getsid(0)
    with open(os.path.join(case, "sid"), "w") as handle:
        handle.write(str(sid))
    with open(os.path.join(case, "clock-port")) as handle:
        port = int(handle.read())
    clock = socket.create_connection(("127.0.0.1", port))
    protocol = clock.makefile("rwb", buffering=0)
    protocol.write(f"HELLO {sid}\n".encode())
    protocol.readline()

    def stamp(name):
        with open(os.path.join(case, "now")) as handle:
            base, real_base, rate = map(float, handle.read().split())
        now = base + (time.time() - real_base if rate else 0)
        with open(os.path.join(case, name), "w") as handle:
            handle.write(f"{now:.6f}\n")

    with open(os.path.join(case, "stdout"), "wb") as out, open(os.path.join(case, "stderr"), "wb") as err:
        status = subprocess.call(command, stdin=subprocess.DEVNULL, stdout=out, stderr=err)
    # No date command, server-thread observation, sleep or cleanup precedes this snapshot.
    snapshot_requests(case)
    stamp("exit-at")
    protocol.write(b"STOP\n")
    protocol.readline()
    with open(os.path.join(case, "survivors"), "w") as handle:
        for pid in os.listdir("/proc"):
            if not pid.isdigit() or int(pid) in (os.getpid(), os.getppid()):
                continue
            try:
                stat = read_stat(f"/proc/{pid}/stat")
            except OSError:  # an exited process: FileNotFoundError, or gVisor's ProcessLookupError
                continue
            fields = stat_fields(stat)
            if int(fields[3]) == sid and fields[0] != "Z":
                handle.write(f"{pid} {stat[stat.index('(') + 1:stat.rindex(')')]}\n")
    with open(os.path.join(case, "status"), "w") as handle:
        handle.write(str(status if status >= 0 else 128 - status))
    protocol.close()
    clock.close()


if len(sys.argv) > 1 and sys.argv[1] == "--launch":
    launch_case(sys.argv[2], sys.argv[3:])
    sys.exit(0)

CASE = sys.argv[1]
HERE = os.path.dirname(os.path.abspath(__file__))
FIXTURES = os.path.join(HERE, "testdata", "wait-in-place")
ANSWER, CAP, KILLAFTER, SLEEP = 0, 1, 2, 3
CLASSES = {"ANSWER": ANSWER, "CAP": CAP, "KILLAFTER": KILLAFTER, "SLEEP": SLEEP}
IDLE_STATES = set("SZTtI")
# /proc/net/tcp states: LISTEN, and those whose handshake or FIN the peer has not acknowledged yet
# (SYN_SENT, SYN_RECV, FIN_WAIT1, LAST_ACK, CLOSING).
TCP_LISTEN = b"0A"
TCP_IN_FLIGHT_STATES = {b"02", b"03", b"04", b"09", b"0B"}
NEVER = math.inf


def path_in_case(name):
    return os.path.join(CASE, name)


def jsonl(name, record, lock=threading.Lock()):
    line = json.dumps(record, separators=(",", ":")) + "\n"
    with lock, open(path_in_case(name), "a") as handle:
        handle.write(line)


def duration(word):
    """Seconds of one GNU duration word (`1.5`, `2m`, `infinity`)."""
    if word in ("inf", "infinity"):
        return NEVER
    match = re.fullmatch(r"([0-9]*\.?[0-9]+)([smhd]?)", word)
    if not match:
        raise ValueError(f"invalid time interval '{word}'")
    return float(match.group(1)) * {"": 1, "s": 1, "m": 60, "h": 3600, "d": 86400}[match.group(2)]


# ---------------------------------------------------------------------------------------------
# The clock


class Timer:
    def __init__(self, fire, what):
        self.fire, self.what = fire, what
        self.alive = True


class Clock:
    def __init__(self, entry):
        self.cv = threading.Condition()
        self.entry = entry
        self.base, self.rbase, self.rate = float(entry), time.time(), 0
        self.timers = []
        self.seq = itertools.count()
        self.events = 0
        self.inflight = 0
        self.holds = 0
        self.stopped = False
        self.sid = None
        self.sid_cache = {}
        self.listeners = []
        self.conns = {}
        self.selector = selectors.DefaultSelector()
        self.write_now()

    # -- time
    def now(self):
        return self.base + (time.time() - self.rbase if self.rate else 0.0)

    def rel(self, when=None):
        """Fake seconds from entry, to the millisecond; a whole second as an integer, which a
        reader's JSON compares and prints as the rows write it."""
        seconds = round((self.now() if when is None else when) - self.entry, 3)
        return int(seconds) if seconds == int(seconds) else seconds

    def write_now(self):
        tmp = path_in_case("now.tmp")
        with open(tmp, "w") as handle:
            handle.write(f"{self.base:.6f} {self.rbase:.6f} {self.rate}\n")
        os.replace(tmp, path_in_case("now"))

    # -- timers (callers hold cv)
    def add(self, seconds, cls, fire, what):
        when = self.now() + seconds if seconds != NEVER else NEVER
        timer = Timer(fire, what)
        if when != NEVER:
            heapq.heappush(self.timers, (when, cls, next(self.seq), timer))
        self.events += 1
        jsonl("clock-log", {"event": "set", "what": what, "t": self.rel(), "seconds": seconds if seconds != NEVER else None,
                            "at": self.rel(when) if when != NEVER else None})
        return timer

    def drop(self, timer):
        if timer.alive:
            timer.alive = False
            self.events += 1
            jsonl("clock-log", {"event": "drop", "what": timer.what, "t": self.rel()})

    def earliest(self):
        while self.timers and not self.timers[0][3].alive:
            heapq.heappop(self.timers)
        return self.timers[0] if self.timers else None

    def fire_due(self, when, cls):
        """Fires every live timer due at `when` in class `cls` (or, with cls None, every one due by
        `when`)."""
        fired = 0
        while True:
            head = self.earliest()
            if head is None or head[0] > when or (cls is not None and (head[0] != when or head[1] != cls)):
                break
            heapq.heappop(self.timers)
            timer = head[3]
            timer.alive = False
            jsonl("clock-log", {"event": "fire", "what": timer.what, "t": self.rel()})
            timer.fire()
            fired += 1
        if fired:
            self.events += 1
        return fired

    # -- held connections run the clock in real time
    def hold(self):
        with self.cv:
            if self.holds == 0:
                self.base, self.rbase, self.rate = self.now(), time.time(), 1
                self.write_now()
            self.holds += 1
            self.events += 1

    def release(self):
        with self.cv:
            self.holds -= 1
            if self.holds == 0:
                self.base, self.rate = self.now(), 0
                self.write_now()
            self.events += 1

    # -- quiescence
    def scan(self):
        """The states of every thread of the case's session, or None while one runs."""
        if self.sid is None:
            return None
        states = {}
        seen = set()
        for name in os.listdir("/proc"):
            if not name.isdigit():
                continue
            pid = int(name)
            seen.add(pid)
            sid = self.sid_cache.get(pid)
            if sid is None:
                try:
                    stat = read_stat(f"/proc/{pid}/stat")
                except (FileNotFoundError, ProcessLookupError):
                    # Listed and gone before its record was read: a process started and ended
                    # within this scan, while every thread the scans see may sleep in a wait for
                    # it, so nothing shows the case at rest.
                    return None
                except OSError:
                    continue
                sid = int(stat_fields(stat)[3])
                self.sid_cache[pid] = sid
            if sid != self.sid:
                continue
            try:
                for tid in os.listdir(f"/proc/{pid}/task"):
                    state = stat_fields(read_stat(f"/proc/{pid}/task/{tid}/stat"))[0]
                    if state not in IDLE_STATES:
                        return None
                    states[(pid, int(tid))] = state
            except OSError:
                return None
        for pid in list(self.sid_cache):
            if pid not in seen:
                del self.sid_cache[pid]
        return states

    def waiting_connections(self):
        socks = [s for s in self.listeners] + [c for c in self.conns]
        try:
            readable, _, _ = select.select(socks, [], [], 0)
        except (OSError, ValueError):
            return True
        return bool(readable)

    def tcp_in_flight(self):
        """True while a socket of the stand-in's ports has bytes queued in either direction, or a
        handshake or FIN its peer has not acknowledged: bytes that reached neither reader yet."""
        ports = {"%04X" % sock.getsockname()[1] for sock in self.listeners}
        try:
            with open("/proc/net/tcp", "rb") as handle:
                table = handle.read()
        except OSError:
            return False
        keys = [f":{port} ".encode() for port in ports]
        if not any(key in table for key in keys):
            return False
        for line in table.splitlines()[1:]:
            if not any(key in line for key in keys):
                continue
            fields = line.split()
            if not {fields[1].rsplit(b":", 1)[1].decode(), fields[2].rsplit(b":", 1)[1].decode()} & ports:
                continue
            if fields[3] == TCP_LISTEN:  # its queue fields are the accept backlog, which select reads
                continue
            sent, unread = (int(part, 16) for part in fields[4].split(b":"))
            if sent or unread or fields[3] in TCP_IN_FLIGHT_STATES:
                return True
        return False

    def owed(self):
        """True while a timer that fired waits for its connection's acknowledgement (callers hold cv)."""
        return any(state["owed"] for state in self.conns.values())

    def quiescent(self):
        with self.cv:
            if self.inflight or self.stopped or self.owed():
                return False
            events = self.events
        if self.waiting_connections():
            return False
        before = None
        # Six reads over 40 ms: gVisor shows a task it has woken as sleeping until its scheduler
        # runs it, which on a busy host took more than the 8 ms that three reads 4 ms apart span.
        for turn in range(6):
            states = self.scan()
            if states is None or (before is not None and states != before):
                return False
            before = states
            if turn < 5:
                time.sleep(0.008)
        if self.tcp_in_flight():
            return False
        with self.cv:
            if self.inflight or self.events != events or self.stopped or self.owed():
                return False
        return not self.waiting_connections()

    # -- the protocol
    def listen(self):
        sock = socket.socket(socket.AF_INET, socket.SOCK_STREAM)
        sock.bind(("127.0.0.1", 0))
        sock.listen(256)
        sock.setblocking(False)
        self.selector.register(sock, selectors.EVENT_READ, None)
        self.listeners.append(sock)
        return sock

    def command(self, conn, line):
        words = line.split()
        if not words:
            return "ERR empty command"
        verb, args = words[0], words[1:]
        with self.cv:
            self.events += 1
            # Any command acknowledges the timer of this connection that fired.
            self.conns[conn]["owed"] = False
            if verb == "HELLO":
                self.sid = int(args[0])
                self.sid_cache.clear()
                return "OK 0"
            if verb == "STOP":
                self.stopped = True
                return "OK 0"
            if verb == "DONE":
                return "OK 0"
            if verb not in CLASSES:
                return f"ERR unknown command {verb}"
            try:
                seconds = sum(duration(word) for word in args) if args else None
            except ValueError as error:
                return f"ERR {error}"
            if seconds is None:
                return "ERR no duration"
            ident = next(self.seq)
            state = self.conns[conn]

            def fire(conn=conn, ident=ident):
                # Called with cv held: the connection now owes its acknowledgement.
                if conn in self.conns:
                    self.conns[conn]["owed"] = True
                try:
                    conn.sendall(f"FIRED {ident}\n".encode())
                except OSError:
                    pass

            if seconds == 0 and verb in ("CAP", "KILLAFTER"):
                seconds = NEVER  # GNU timeout: a duration of 0 disables that timeout
            timer = self.add(seconds, CLASSES[verb], fire, f"{verb.lower()} {' '.join(args)}")
            state["timers"].append(timer)
            return f"OK {ident}"

    def close(self, conn):
        with self.cv:
            state = self.conns.pop(conn, None)
            if state:
                for timer in state["timers"]:
                    self.drop(timer)
            self.events += 1
        try:
            self.selector.unregister(conn)
        except (KeyError, ValueError):
            pass
        conn.close()

    def serve_protocol(self, timeout):
        for key, _ in self.selector.select(timeout):
            sock = key.fileobj
            if sock in self.listeners:
                try:
                    conn, _ = sock.accept()
                except BlockingIOError:
                    continue
                conn.setblocking(False)
                with self.cv:
                    self.conns[conn] = {"buffer": b"", "timers": [], "owed": False}
                    self.events += 1
                self.selector.register(conn, selectors.EVENT_READ, None)
                continue
            try:
                data = sock.recv(4096)
            except (BlockingIOError, InterruptedError):
                continue
            except OSError:
                data = b""
            if not data:
                self.close(sock)
                continue
            state = self.conns.get(sock)
            if state is None:
                continue
            state["buffer"] += data
            while b"\n" in state["buffer"]:
                line, state["buffer"] = state["buffer"].split(b"\n", 1)
                reply = self.command(sock, line.decode(errors="replace").strip())
                try:
                    sock.setblocking(True)
                    sock.sendall((reply + "\n").encode())
                    sock.setblocking(False)
                except OSError:
                    pass

    def run(self):
        while True:
            self.serve_protocol(0.002)
            with self.cv:
                if self.stopped:
                    continue
                if self.rate:
                    self.fire_due(self.now(), None)
                    continue
                head = self.earliest()
            if head is None:
                time.sleep(0.002)
                continue
            if not self.quiescent():
                continue
            with self.cv:
                head = self.earliest()
                if head is None or self.rate or self.stopped:
                    continue
                when, cls = head[0], head[1]
                if when > self.base:
                    self.base = when
                    self.write_now()
                self.fire_due(when, cls)


# ---------------------------------------------------------------------------------------------
# The scenario


def iso(epoch):
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(epoch))


def parse_iso(text):
    return calendar.timegm(time.strptime(text, "%Y-%m-%dT%H:%M:%SZ"))


def at_time(word):
    """`T` or `>T`: (seconds, strict)."""
    return (float(word[1:]), True) if word.startswith(">") else (float(word), False)


def load_fixture(spec):
    name, _, ident = spec.partition("@")
    path = os.path.join(FIXTURES, name)
    with open(path) as handle:
        data = json.load(handle)
    return data, (int(ident) if ident else None)


def jobs_of(data):
    """The job objects of a fixture: a job, a list page ({"jobs": [...]}) or a list of either."""
    if isinstance(data, list):
        return [job for item in data for job in jobs_of(item)]
    if "jobs" in data:
        return data["jobs"]
    return [data]


class Scenario:
    def __init__(self, path):
        self.entry = 1796464800.0
        self.repo = "cybermonklabs/legion"
        self.run = 1
        self.jobs = []  # each: dict(key, id, base, patches, listed=(t, strict) or None or "never")
        self.by_key = {}
        self.artifacts = []
        self.annotations = {}
        self.logs = {}
        self.rules = []
        self.responses = {}
        with open(path) as handle:
            lines = handle.read().splitlines()
        for number, line in enumerate(lines, 1):
            # A comment is a line of its own, and shlex reads no comment inside a line.
            words = [] if line.lstrip().startswith("#") else shlex.split(line)
            if not words:
                continue
            try:
                getattr(self, "d_" + words[0])(*words[1:])
            except Exception as error:  # a scenario the harness wrote wrong: say which line
                raise SystemExit(f"wait-in-place-stand-in.py: scenario line {number} ({line!r}): {error!r}")

    def t(self, rel):
        return self.entry + rel

    @staticmethod
    def options(words, keys):
        """A directive's options: each word `key=value` with a key of `keys`, and the bare word
        `ratelimit` where `keys` holds it. Any other word is a slip of the scenario's, and raises."""
        opts = {}
        for word in words:
            key, equals, value = word.partition("=")
            if word == "ratelimit" and word in keys:
                opts[word] = True
            elif equals and key in keys and key != "ratelimit":
                opts[key] = value
            else:
                raise ValueError(f"{word!r} is no option of this directive, whose options are {' '.join(keys)}")
        return opts

    def value(self, field, text):
        if field.endswith("_at"):
            if text == "null":
                return None
            try:
                return iso(self.t(float(text)))
            except ValueError:
                return text
        try:
            return json.loads(text)
        except ValueError:
            return text

    def d_entry(self, epoch):
        self.entry = float(epoch)

    def d_repo(self, repo):
        self.repo = repo

    def d_run(self, run):
        self.run = int(run)

    def d_job(self, key, ident, name, *words):
        opts = self.options(words, ("fixture", "listed", "end", "start"))
        if "fixture" in opts:
            data, want = load_fixture(opts["fixture"])
            found = [j for j in jobs_of(data) if want is None or j.get("id") == want]
            if not found:
                raise ValueError(f"no job {want} in {opts['fixture']}")
            base = copy.deepcopy(found[0])
        else:
            base = {"run_attempt": 1, "status": "queued", "conclusion": None, "created_at": iso(self.t(-600)),
                    "started_at": iso(self.t(-600)), "completed_at": None, "steps": [], "runner_name": "",
                    "labels": ["ubuntu-24.04-arm"], "runner_id": 0, "workflow_name": "CI", "head_branch": "main"}
        base["id"] = int(ident)
        base["name"] = name
        # Renaming a captured job also renames the REST identity its classifier follows.
        base["check_run_url"] = f"http://api.github.localhost/repos/{self.repo}/check-runs/{ident}"
        base["url"] = f"http://api.github.localhost/repos/{self.repo}/actions/jobs/{ident}"
        for which, field in (("end", "completed_at"), ("start", "started_at")):
            if which not in opts:
                continue
            if not base.get(field):
                raise ValueError(f"{which}= moves the record's {field}, which this record does not hold")
            shift = self.t(float(opts[which])) - parse_iso(base[field])
            for f in ("created_at", "started_at", "completed_at"):
                if base.get(f):
                    base[f] = iso(parse_iso(base[f]) + shift)
            for step in base.get("steps") or []:
                for f in ("started_at", "completed_at"):
                    if step.get(f):
                        step[f] = iso(parse_iso(step[f]) + shift)
        listed = None
        if "listed" in opts:
            listed = "never" if opts["listed"] == "never" else at_time(opts["listed"])
        job = {"key": key, "id": int(ident), "base": base, "patches": [], "listed": listed}
        if key in self.by_key:  # a job given again replaces the earlier one, in its place
            self.jobs[next(i for i, j in enumerate(self.jobs) if j is self.by_key[key])] = job
        else:
            self.jobs.append(job)
        self.by_key[key] = job

    def job(self, ref):
        if ref in self.by_key:
            return self.by_key[ref]
        for job in self.jobs:
            if str(job["id"]) == ref:
                return job
        raise KeyError(ref)

    def fields(self, words):
        """The values of `field=value` words, each as value() reads it."""
        return {field: self.value(field, text) for field, _, text in (word.partition("=") for word in words)}

    def patch(self, key, when, change):
        """From `when`, the job's record takes this change, after the job's earlier ones."""
        job = self.job(key)
        at, strict = at_time(when)
        job["patches"].append((at, strict, len(job["patches"]), change))

    def d_set(self, key, when, *words):
        self.patch(key, when, ("set", self.fields(words)))

    def d_step(self, key, when, name, *words):
        self.patch(key, when, ("step", name, self.fields(words)))

    def d_filler(self, fixture, *words):
        opts = self.options(words, ("exclude", "count"))
        data, _ = load_fixture(fixture)
        exclude = re.compile(opts["exclude"]) if "exclude" in opts else None
        count = int(opts.get("count", "100000"))
        for job in jobs_of(data):
            if count <= 0:
                break
            if exclude and exclude.search(job["name"]):
                continue
            entry = {"key": f"filler-{job['id']}", "id": job["id"], "base": copy.deepcopy(job), "patches": [],
                     "listed": None}
            self.jobs.append(entry)
            count -= 1

    def d_artifact(self, ident, name, created, *words):
        opts = self.options(words, ("visible", "expired", "zip", "fixture"))
        record = {}
        if "fixture" in opts:
            data, _ = load_fixture(opts["fixture"])
            found = [a for a in data["artifacts"] if a["id"] == int(ident)]
            if not found:
                raise ValueError(f"no artifact {ident} in {opts['fixture']}")
            record = copy.deepcopy(found[0])
        created_at = self.t(float(created))
        zip_path = opts.get("zip")
        data = b""
        if zip_path:
            with open(zip_path, "rb") as handle:
                data = handle.read()
        record.update({
            "id": int(ident), "name": name,
            "size_in_bytes": len(data) if data else int(record.get("size_in_bytes", 1024)),
            "url": f"http://api.github.localhost/repos/{self.repo}/actions/artifacts/{ident}",
            "archive_download_url": f"http://api.github.localhost/repos/{self.repo}/actions/artifacts/{ident}/zip",
            "expired": opts.get("expired", "false") == "true",
            "created_at": iso(created_at), "updated_at": iso(created_at),
            "expires_at": iso(created_at + 90 * 86400),
        })
        record.setdefault("node_id", f"MDg6QXJ0aWZhY3Q{ident}")
        record.setdefault("workflow_run", {"id": self.run, "repository_id": 1, "head_repository_id": 1,
                                           "head_branch": "main", "head_sha": "0" * 40})
        record["workflow_run"]["id"] = self.run
        if data:
            record["digest"] = "sha256:" + hashlib.sha256(data).hexdigest()
        else:
            record.setdefault("digest", "sha256:" + hashlib.sha256(f"{ident}".encode()).hexdigest())
        visible = at_time(opts["visible"]) if "visible" in opts else (float(created), False)
        self.artifacts.append({"record": record, "visible": visible, "zip": data})

    def d_annotations(self, key, path):
        with open(os.path.join(FIXTURES, path)) as handle:
            self.annotations[str(self.job(key)["id"])] = json.load(handle)

    def d_log(self, key, path):
        ident = str(self.job(key)["id"])
        if path == "404":
            self.logs[ident] = None
            return
        with open(os.path.join(FIXTURES, path), "rb") as handle:
            self.logs[ident] = handle.read()

    def d_rule(self, route, *words):
        opts = self.options(words, ("job", "page", "call", "from", "until", "name", "cost", "status", "ratelimit"))
        if "job" in opts:
            opts["job"] = self.job(opts["job"])["id"]
        for key in ("from", "until"):
            if key in opts:
                opts[key] = float(opts[key])
        self.rules.append({"route": route, **opts})

    def d_response(self, method, route, path, *words):
        opts = self.options(words, ("status",))
        self.responses[(method, route)] = (path, int(opts.get("status", "200")))

    # -- the scenario at a time
    @staticmethod
    def applies(at, strict, rel):
        return rel > at if strict else rel >= at

    def record(self, job, rel):
        record = copy.deepcopy(job["base"])
        record["run_id"] = self.run
        for at, strict, _, patch in sorted(job["patches"], key=lambda p: (p[0], p[2])):
            if not self.applies(at, strict, rel):
                continue
            if patch[0] == "set":
                record.update(patch[1])
            else:
                _, name, fields = patch
                steps = record.setdefault("steps", [])
                found = [s for s in steps if s.get("name") == name]
                if fields.get("remove") is True:
                    record["steps"] = [s for s in steps if s.get("name") != name]
                    continue
                if found:
                    step = found[0]
                else:
                    step = {"name": name, "status": "pending", "conclusion": None,
                            "number": max([s.get("number", 0) for s in steps] + [0]) + 1,
                            "started_at": None, "completed_at": None}
                    steps.append(step)
                step.update(fields)
        return record

    def listed(self, job, rel):
        if job["listed"] is None:
            return True
        if job["listed"] == "never":
            return False
        at, strict = job["listed"]
        return self.applies(at, strict, rel)

    def visible(self, artifact, rel):
        at, strict = artifact["visible"]
        return self.applies(at, strict, rel)


# ---------------------------------------------------------------------------------------------
# The HTTP stand-in

ROUTES = [
    ("list", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/actions/runs/(?P<run>\d+)(?:/attempts/\d+)?/jobs$")),
    ("job", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/actions/jobs/(?P<id>\d+)$")),
    ("logs", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/actions/jobs/(?P<id>\d+)/logs$")),
    ("artifacts", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/actions/runs/(?P<run>\d+)/artifacts$")),
    ("artifact", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/actions/artifacts/(?P<id>\d+)$")),
    ("zip", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/actions/artifacts/(?P<id>\d+)/zip$")),
    ("annotations", re.compile(r"^/repos/(?P<repo>[^/]+/[^/]+)/check-runs/(?P<id>\d+)/annotations$")),
    ("rate_limit", re.compile(r"^/rate_limit$")),
    ("blob", re.compile(r"^/_blob/(?P<id>\d+)$")),
    ("logblob", re.compile(r"^/_log/(?P<id>\d+)$")),
]
REQUESTS = itertools.count(1)
CALLS = {}
CALLS_LOCK = threading.Lock()


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.0"
    server_version = "wait-in-place-stand-in"
    sys_version = ""

    def setup(self):
        super().setup()
        self.counted = True  # the server counted this connection in flight when it accepted it

    def uncount(self):
        if self.counted:
            with CLOCK.cv:
                CLOCK.inflight -= 1
                CLOCK.events += 1
            self.counted = False

    def finish(self):
        try:
            super().finish()
        finally:
            self.uncount()

    def log_message(self, *args):
        pass

    def client_closed(self):
        try:
            readable, _, _ = select.select([self.connection], [], [], 0)
            if not readable:
                return False
            return self.connection.recv(1, socket.MSG_PEEK) == b""
        except OSError:
            return True

    def park(self, seconds):
        """Waits until fake start + seconds; False when the client closed the connection first."""
        event = threading.Event()

        def fire():
            CLOCK.inflight += 1  # the clock holds cv: the answer is in flight until the client closes
            self.counted = True
            event.set()

        with CLOCK.cv:
            timer = CLOCK.add(seconds, ANSWER, fire, f"answer {self.seq}")
            CLOCK.inflight -= 1
            self.counted = False
        while not event.wait(0.02):
            if self.client_closed():
                with CLOCK.cv:
                    CLOCK.drop(timer)
                    if event.is_set():
                        return True
                self.note({"event": "closed", "t": CLOCK.rel()})
                return False
        return True

    def hold_open(self):
        CLOCK.hold()
        self.uncount()
        try:
            while not self.client_closed():
                time.sleep(0.01)
        finally:
            CLOCK.release()
        self.note({"event": "closed", "t": CLOCK.rel()})

    def note(self, record):
        jsonl("requests", {"seq": self.seq, **record})

    def drain(self):
        """After the answer: wait (5 real seconds at most) for the client to read it and close."""
        try:
            self.wfile.flush()
            self.connection.shutdown(socket.SHUT_WR)
            deadline = time.time() + 5
            while time.time() < deadline:
                readable, _, _ = select.select([self.connection], [], [], 0.05)
                if readable and self.connection.recv(65536) == b"":
                    break
        except OSError:
            pass

    def send(self, status, body=b"", headers=(), content_type="application/json; charset=utf-8", etag=None):
        self.send_response(status)
        if body or status not in (204, 304):
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(body)))
        for name, value in headers:
            self.send_header(name, value)
        self.end_headers()
        if body:
            self.wfile.write(body)
        self.note({"event": "end", "t": CLOCK.rel(), "status": status, "etag": etag})
        self.drain()

    def send_json(self, status, obj, headers=()):
        self.send(status, json.dumps(obj, separators=(",", ":")).encode(), headers)

    def keep(self, obj):
        os.makedirs(path_in_case("bodies"), exist_ok=True)
        with open(path_in_case(f"bodies/{self.seq}.json"), "w") as handle:
            json.dump(obj, handle, separators=(",", ":"))

    def rule_for(self, route, job, page, name, rel):
        """The first rule that matches this request. A rule's call= counts the requests of its
        route for its job (job=), else for its page (page=), else of the route."""
        counts = {}
        with CALLS_LOCK:
            for key in ((route,), (route, "job", job), (route, "page", page)):
                CALLS[key] = CALLS.get(key, 0) + 1
                counts[key] = CALLS[key]
        for rule in SCENARIO.rules:
            if rule["route"] != route:
                continue
            if "job" in rule and rule["job"] != job:
                continue
            if "page" in rule and str(page) != rule["page"]:
                continue
            if "name" in rule and rule["name"] != name:
                continue
            if "call" in rule:
                key = (route, "job", job) if "job" in rule else (route, "page", page) if "page" in rule else (route,)
                if int(rule["call"]) != counts[key]:
                    continue
            if "from" in rule and rel < rule["from"]:
                continue
            if "until" in rule and rel >= rule["until"]:
                continue
            return rule
        return {}

    def do_GET(self):
        custom = SCENARIO.responses.get(("GET", urllib.parse.urlsplit(self.path).path))
        if custom:
            return self.custom_response(custom)
        url = urllib.parse.urlsplit(self.path)
        query = urllib.parse.parse_qs(url.query)
        route, match = None, None
        for name, pattern in ROUTES:
            match = pattern.match(url.path)
            if match:
                route = name
                break
        groups = match.groupdict() if match else {}
        job = int(groups["id"]) if route in ("job", "logs", "annotations") else None
        page = int(query.get("page", ["1"])[0])
        name = query.get("name", [None])[0]
        start = CLOCK.now()
        rel = CLOCK.rel(start)
        self.seq = next(REQUESTS)
        self.note({"event": "start", "t": rel, "method": self.command, "path": url.path,
                   "route": route, "job": job, "page": page, "name": name,
                   "inm": self.headers.get("If-None-Match"), "auth": bool(self.headers.get("Authorization"))})
        if (route is None or (groups.get("repo") and groups["repo"] != SCENARIO.repo)
                or (groups.get("run") and int(groups["run"]) != SCENARIO.run)):
            return self.refuse(404, False)
        rule = self.rule_for(route, job, page, name, rel)
        cost = rule.get("cost", "0")
        if cost == "hold":
            return self.hold_open()
        seconds = NEVER if cost == "never" else float(cost)
        if seconds and not self.park(seconds):
            return None
        if "status" in rule:
            return self.refuse(int(rule["status"]), rule.get("ratelimit", False))
        getattr(self, "r_" + route)(groups, query, rel)
        return None

    def custom_response(self, response):
        path, status = response
        self.seq = next(REQUESTS)
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length) if length else b""
        self.note({"event": "start", "t": CLOCK.rel(), "method": self.command,
                   "path": urllib.parse.urlsplit(self.path).path, "route": "response",
                   "request_body": json.loads(body) if body else None})
        with open(path, "rb") as handle:
            return self.send(status, handle.read())

    def do_POST(self):
        response = SCENARIO.responses.get(("POST", urllib.parse.urlsplit(self.path).path))
        if response:
            return self.custom_response(response)
        self.seq = next(REQUESTS)
        self.note({"event": "start", "t": CLOCK.rel(), "method": "POST",
                   "path": self.path, "route": "unexpected"})
        return self.refuse(404, False)

    def refuse(self, status, ratelimit):
        headers = []
        message = {502: "Server Error", 503: "Service Unavailable", 404: "Not Found", 410: "Gone",
                   500: "Server Error"}.get(status, "Refused")
        if ratelimit:
            reset = int(CLOCK.now()) + 60
            headers = [("x-ratelimit-limit", "15000"), ("x-ratelimit-remaining", "0"), ("x-ratelimit-used", "15000"),
                       ("x-ratelimit-reset", str(reset)), ("x-ratelimit-resource", "core"), ("Retry-After", "60")]
            message = "API rate limit exceeded for installation ID 1."
        self.send_json(status, {"message": message, "documentation_url": "https://docs.github.com/rest",
                                "status": str(status)}, headers)

    @staticmethod
    def window(items, query):
        per_page = min(int(query.get("per_page", ["30"])[0]), 100)
        page = int(query.get("page", ["1"])[0])
        return items[(page - 1) * per_page: page * per_page], per_page, page

    def link(self, query, per_page, page, total):
        last = max(1, math.ceil(total / per_page))
        host = self.headers.get("Host", "api.github.localhost")
        path = urllib.parse.urlsplit(self.path).path

        def at(n):
            q = dict((k, v[0]) for k, v in query.items())
            q["page"] = str(n)
            return f"<http://{host}{path}?{urllib.parse.urlencode(q)}>"

        parts = []
        if page < last:
            parts += [f'{at(page + 1)}; rel="next"', f'{at(last)}; rel="last"']
        if page > 1:
            parts += [f'{at(1)}; rel="first"', f'{at(page - 1)}; rel="prev"']
        return [("Link", ", ".join(parts))] if parts else []

    def r_list(self, groups, query, rel):
        listed = [SCENARIO.record(job, rel) for job in SCENARIO.jobs if SCENARIO.listed(job, rel)]
        items, per_page, page = self.window(listed, query)
        body = {"total_count": len(listed), "jobs": items}
        self.keep(body)
        self.send_json(200, body, self.link(query, per_page, page, len(listed)))

    def r_job(self, groups, query, rel):
        found = [job for job in SCENARIO.jobs if job["id"] == int(groups["id"])]
        if not found:
            return self.refuse(404, False)
        record = SCENARIO.record(found[0], rel)
        body = json.dumps(record, separators=(",", ":")).encode()
        digest = hashlib.sha256(body).hexdigest()
        asked = [tag.strip() for tag in (self.headers.get("If-None-Match") or "").split(",") if tag.strip()]
        if f'W/"{digest}"' in asked or f'"{digest}"' in asked:
            return self.send(304, b"", [("ETag", f'"{digest}"')], etag=f'"{digest}"')
        self.keep(record)
        return self.send(200, body, [("ETag", f'W/"{digest}"')], etag=f'W/"{digest}"')

    def r_artifacts(self, groups, query, rel):
        name = query.get("name", [None])[0]
        held = [a["record"] for a in SCENARIO.artifacts if SCENARIO.visible(a, rel) and (name is None or a["record"]["name"] == name)]
        items, per_page, page = self.window(held, query)
        self.send_json(200, {"total_count": len(held), "artifacts": items}, self.link(query, per_page, page, len(held)))

    def artifact(self, ident, rel):
        found = [a for a in SCENARIO.artifacts if a["record"]["id"] == int(ident) and SCENARIO.visible(a, rel)]
        return found[0] if found else None

    def r_artifact(self, groups, query, rel):
        found = self.artifact(groups["id"], rel)
        if found is None:
            return self.refuse(404, False)
        return self.send_json(200, found["record"])

    def r_zip(self, groups, query, rel):
        if self.artifact(groups["id"], rel) is None:
            return self.refuse(404, False)
        host = self.headers.get("Host", "api.github.localhost")
        return self.send(302, b"", [("Location", f"http://{host}/_blob/{groups['id']}")])

    def r_blob(self, groups, query, rel):
        found = self.artifact(groups["id"], rel)
        if found is None:
            return self.refuse(404, False)
        data = found["zip"]
        offset = 0
        ranged = re.match(r"bytes=(\d+)-", self.headers.get("Range", ""))
        if ranged:
            offset = int(ranged.group(1))
        headers = [("Content-Range", f"bytes {offset}-{len(data) - 1}/{len(data)}")] if offset else []
        return self.send(206 if offset else 200, data[offset:], headers, content_type="application/zip")

    def r_annotations(self, groups, query, rel):
        items, _, _ = self.window(SCENARIO.annotations.get(groups["id"], []), query)
        return self.send_json(200, items)

    def r_logs(self, groups, query, rel):
        host = self.headers.get("Host", "api.github.localhost")
        return self.send(302, b"", [("Location", f"http://{host}/_log/{groups['id']}")])

    def r_logblob(self, groups, query, rel):
        data = SCENARIO.logs.get(groups["id"])
        if data is None:
            body = (b'\xef\xbb\xbf<?xml version="1.0" encoding="utf-8"?><Error><Code>BlobNotFound</Code>'
                    b"<Message>The specified blob does not exist.</Message></Error>")
            return self.send(404, body, content_type="application/xml")
        return self.send(200, data, content_type="text/plain; charset=utf-8")

    def r_rate_limit(self, groups, query, rel):
        bucket = {"limit": 15000, "used": 0, "remaining": 15000, "reset": int(CLOCK.now()) + 3600}
        return self.send_json(200, {"resources": {"core": bucket, "graphql": dict(bucket, limit=5000)}, "rate": bucket})


class Server(socketserver.ThreadingTCPServer):
    daemon_threads = True
    allow_reuse_address = True
    request_queue_size = 256

    def get_request(self):
        # Counted in flight before the accept: the clock reads the listener's queue before it, and
        # this count after it, so a connection is never between the two unseen.
        with CLOCK.cv:
            CLOCK.inflight += 1
            CLOCK.events += 1
        try:
            return super().get_request()
        except BaseException:
            with CLOCK.cv:
                CLOCK.inflight -= 1
            raise

    def handle_error(self, request, client_address):
        # A client a timeout killed leaves a closed socket: no fault of the stand-in's.
        if not isinstance(sys.exc_info()[1], ConnectionError):
            super().handle_error(request, client_address)

def report_consumer(repo, case, source, mode, variant):
    """Use an actual wait's output, not a fabricated marker, to build CL9's consumer."""
    import yaml
    from workflow_paths import UniqueKeyLoader

    with open(os.path.join(source, "status")) as handle:
        assert handle.read().strip() == "1", "the real wait must have returned 1"
    with open(os.path.join(source, "output")) as handle:
        upstream = next(line.strip().split("=", 1)[1] for line in handle if line.startswith("upstream="))
    with open(os.path.join(source, "all")) as handle:
        marker = next(line.strip() for line in handle if line.startswith("::error::cancelled from outside"))
    with open(os.path.join(source, "exit-at")) as handle:
        end = float(handle.read())
    workflow = "dispatch-browser.yaml" if mode == "shard" else "ci-job-tool-fallback.yaml"
    with open(os.path.join(repo, ".github/workflows", workflow)) as handle:
        document = yaml.load(handle, Loader=UniqueKeyLoader)
    definition = document["jobs"][mode if mode == "shard" else "tool-fallback"]
    waits = [step for step in definition["steps"] if step.get("id") == "wait"]
    assert len(waits) == 1, f"{workflow} has no unique wait step"
    wait = waits[0]
    assert wait.get("name") and "${{" not in wait["name"], "the wait needs a literal name"
    name = "dispatch-browser / shard (1)" if mode == "shard" else "tool-fallback / tool-fallback"
    consumer_id = 144351028927 if mode == "shard" else 144691453475
    # Keep the whole jobs list and update each polled record with the last observed 200 body.
    with open(os.path.join(source, "reqs.json")) as handle:
        requests = json.load(handle)
    jobs = {}
    for request in requests:
        path = os.path.join(source, "bodies", f'{request["seq"]}.json')
        if not os.path.exists(path):
            continue
        with open(path) as handle:
            body = json.load(handle)
        if request["route"] == "list":
            jobs.update((job["id"], job) for job in body["jobs"])
        elif request["route"] == "job":
            jobs[body["id"]] = body
    consumer = jobs[consumer_id]
    consumer.update(status="completed", conclusion="failure", completed_at=iso(end + 1))
    consumer["steps"] = [
        {"name": wait["name"], "number": 1, "status": "completed", "conclusion": "failure",
         "started_at": iso(1796464800), "completed_at": iso(end)},
        {"name": "Report ci-ok when this job decides a merge-group run", "number": 2,
         "status": "completed", "conclusion": "success", "started_at": iso(end),
         "completed_at": iso(end + 1)},
    ]
    error = marker.removeprefix("::error::")
    annotations = [{"annotation_level": "failure", "message": error},
                   {"annotation_level": "failure", "message": "Process completed with exit code 1."}]
    stamp = iso(end)[:-1]
    lines = [f'{iso(1796464800)} ##[group]Run .github/scripts/wait-in-place.sh',
             f"{stamp}.0982303Z ##[error]{error}",
             f"{stamp}.1054454Z ##[error]Process completed with exit code 1.",
             f"{stamp}.1134454Z ##[group]Run .github/scripts/ci-ok-report.sh"]
    if variant == "annotation":
        annotations.append({"annotation_level": "failure", "message": "another real failure"})
    elif variant == "step":
        consumer["steps"].append(dict(consumer["steps"][0], name="another failing step", number=3))
    elif variant == "no-exit":
        del lines[2]
    elif variant == "intervening-group":
        lines.insert(2, f"{stamp}.1000000Z ##[group]Run another step")
    elif variant == "unnamed":
        consumer["steps"][0]["name"] = "Run .github/scripts/wait-in-place.sh"
    elif variant == "producer-word":
        producer = upstream.rsplit(" / ", 1)[-1]
        for field in ("run", "env", "with"):
            if field in wait:
                value = wait[field]
                if isinstance(value, dict):
                    wait[field] = {k: re.sub(rf"\b{re.escape(producer)}\b", "unrelated", str(v))
                                   for k, v in value.items()}
                else:
                    wait[field] = re.sub(rf"\b{re.escape(producer)}\b", "unrelated", value)
        with open(os.path.join(repo, ".github/workflows", workflow), "w") as handle:
            yaml.dump(document, handle, sort_keys=False)
    elif variant == "producer-map":
        path = os.path.join(repo, ".github/wait-in-place-producers.yaml")
        with open(path) as handle:
            mapping = yaml.load(handle, Loader=UniqueKeyLoader)
        mapping["tool-fallback"] = []
        with open(path, "w") as handle:
            yaml.dump(mapping, handle, sort_keys=False)
    for filename, value in (("jobs.json", list(jobs.values())), ("consumer-annotations.json", annotations)):
        with open(os.path.join(case, filename), "w") as handle:
            json.dump(value, handle)
    with open(os.path.join(case, "consumer-log"), "w") as handle:
        handle.write("\n".join(lines) + "\n")
    with open(os.path.join(case, "scenario"), "a") as handle:
        handle.write(f"filler {shlex.quote(os.path.join(case, 'jobs.json'))}\n")
        handle.write(f"annotations {consumer_id} {shlex.quote(os.path.join(case, 'consumer-annotations.json'))}\n")
        log = "404" if variant == "log-404" else shlex.quote(os.path.join(case, "consumer-log"))
        handle.write(f"log {consumer_id} {log}\n")
        # Serve the producer's exact evidence too: CL9 must recursively class it outside.
        source_scenario = Scenario(os.path.join(source, "scenario"))
        producer = next(job for job in jobs.values() if job["name"] == upstream)
        ident = str(producer["id"])
        path = os.path.join(case, "producer-annotations")
        with open(path, "w") as out:
            json.dump(source_scenario.annotations.get(ident, []), out)
        handle.write(f"annotations {ident} {shlex.quote(path)}\n")
        path = os.path.join(case, "producer-log")
        with open(path, "wb") as out:
            out.write(source_scenario.logs.get(ident) or b"")
        handle.write(f"log {ident} {shlex.quote(path)}\n")
    print(name)


if sys.argv[1] == "--report-consumer":
    report_consumer(*sys.argv[2:])
    sys.exit(0)

SCENARIO = Scenario(path_in_case("scenario"))
CLOCK = Clock(SCENARIO.entry)
httpd = Server(("127.0.0.1", 0), Handler)
CLOCK.listeners.append(httpd.socket)
clock_socket = CLOCK.listen()
threading.Thread(target=CLOCK.run, daemon=True).start()
for name, port in (("clock-port", clock_socket.getsockname()[1]), ("http-port", httpd.server_address[1])):
    with open(path_in_case(name + ".tmp"), "w") as handle:
        handle.write(str(port))
    os.replace(path_in_case(name + ".tmp"), path_in_case(name))
httpd.serve_forever(poll_interval=0.05)
