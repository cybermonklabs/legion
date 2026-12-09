// Diagnostic only: no product imports, arbitrary command execution, or production protocol.
// Standalone CI form: copy this one file to the selected Bazel Bun-test source directory.
// The only wrapper difference is test(...) instead of CLI argument parsing.
// The ordinary CLI file never imports bun:test.
// Real-clock guards bound live fork/exec and kernel cleanup; fake clocks cannot bound those.
// BEGIN IDENTICAL PROBE BODY
import { accessSync, constants, realpathSync, statSync } from "node:fs";
import { mkdir, writeFile } from "node:fs/promises";
import { connect, type Socket } from "node:net";
import { basename, delimiter, isAbsolute, join, resolve } from "node:path";

const pythonSource = String.raw`
import errno, json, os, signal, socket, struct, sys, time

report = {"ok": False, "failures": [], "fixtures": [], "reaped": [], "signalled": []}
stage = "python-version"
channel = None
libc = None
self_pid = os.getpid()
held_fds = set()
possible_children = set()

class Fault(Exception):
    pass

def require(ok, name):
    if not ok:
        raise Fault(name)

def fail(exc, at):
    report["failures"].append({"name": str(exc) if isinstance(exc, Fault) else at,
                               "stage": at, "exception": type(exc).__name__, "errno": getattr(exc, "errno", None)})

def interrupt(signum, frame):
    raise Fault("diagnostic-deadline-" + stage if signum == signal.SIGALRM else "diagnostic-signal-" + signal.Signals(signum).name)

# These bounds protect only this diagnostic. Leaves also have their own death alarm.
signal.signal(signal.SIGALRM, interrupt)
signal.signal(signal.SIGTERM, interrupt)
signal.signal(signal.SIGINT, interrupt)
signal.signal(signal.SIGCHLD, signal.SIG_DFL)
signal.alarm(15)

def read_bytes(path):
    with open(path, "rb") as f:
        return f.read()

def children(pid):
    path = "/proc/%d/task/%d/children" % (pid, pid)
    raw = read_bytes(path)
    values = [int(n) for n in raw.split()]
    require(all(n > 1 and n != pid for n in values), "owned-children-pids")
    return path, raw, values

def proc_stat(pid):
    raw = read_bytes("/proc/%d/stat" % pid)
    tail = raw[raw.rfind(b")") + 2:].split()
    return raw, {"pid": pid, "state": tail[0].decode("ascii"), "ppid": int(tail[1]),
                 "pgrp": int(tail[2]), "session": int(tail[3]), "starttime": int(tail[19])}

def snapshot(label, pids):
    rows = []
    for pid in pids:
        raw, expected = proc_stat(pid)
        path, child_raw, child_pids = children(pid)
        comm = read_bytes("/proc/%d/comm" % pid)
        rows.append({"pid": pid, "stat": {"path": "/proc/%d/stat" % pid, "text": raw.decode("ascii")},
                     "comm": {"path": "/proc/%d/comm" % pid, "text": comm.decode("ascii")},
                     "children": {"path": path, "text": child_raw.decode("ascii"), "expected": child_pids},
                     "expected": expected})
    report["fixtures"].append({"stage": label, "capture": 'open(path, "rb").read()', "processes": rows})

def task_check(label):
    tids = sorted(int(n) for n in os.listdir("/proc/self/task"))
    report.setdefault("tasks", []).append({"stage": label, "tids": tids, "count": len(tids)})
    require(tids == [self_pid], "exactly-one-python-task-" + label)

def send_frame(value):
    data = json.dumps(value, separators=(",", ":")).encode("utf-8")
    channel.sendall(struct.pack("!I", len(data)) + data)

def exact(n):
    chunks = []
    while n:
        part = channel.recv(n)
        require(bool(part), "socket-fd-truncated-frame")
        chunks.append(part)
        n -= len(part)
    return b"".join(chunks)

def name_process(name):
    answer = libc.prctl(15, name, 0, 0, 0)
    require(answer == 0, "fixture-set-comm")

def pipe():
    r, w = os.pipe()
    held_fds.update((r, w))
    return r, w

def close_fd(fd):
    if fd in held_fds:
        held_fds.remove(fd)
        os.close(fd)

def redirect_stdio_to_devnull():
    fd = os.open("/dev/null", os.O_RDWR)
    try:
        os.dup2(fd, 1)
        os.dup2(fd, 2)
    finally:
        if fd > 2:
            os.close(fd)

def line(fd):
    out = bytearray()
    while not out.endswith(b"\n"):
        chunk = os.read(fd, 1)
        require(bool(chunk), "fixture-handshake-eof")
        out.extend(chunk)
    return json.loads(out)

def fixture_parent(command_r, info_w, life_r):
    # No fixture keeps fd 3 (or any Bun output pipe) alive.
    channel.close()
    redirect_stdio_to_devnull()
    signal.signal(signal.SIGALRM, signal.SIG_DFL)
    signal.signal(signal.SIGTERM, signal.SIG_DFL)
    signal.signal(signal.SIGINT, signal.SIG_DFL)
    signal.alarm(10)
    try:
        name_process(b"probe p) name")
        os.write(info_w, json.dumps({"pid": os.getpid()}).encode() + b"\n")
        require(os.read(command_r, 1) == b"b", "fixture-build-command")
        ready_r, ready_w = os.pipe()
        leaves = {}
        for kind, token in (("orphan", b"o"), ("setsid", b"s"), ("zombie", b"z")):
            pid = os.fork()
            if pid == 0:
                try:
                    signal.alarm(10)
                    os.close(ready_r)
                    os.close(command_r)
                    os.close(info_w)
                    name_process(("probe " + kind).encode())
                    if kind == "setsid":
                        os.setsid()
                    os.write(ready_w, token)
                    os.close(ready_w)
                    if kind == "zombie":
                        os._exit(23)
                    # Only the subreaper holds a writer; EOF also ends a leaf on failure.
                    while os.read(life_r, 1):
                        pass
                    os._exit(61)
                except BaseException:
                    os._exit(62)
            leaves[kind] = pid
        os.close(ready_w)
        ready = b""
        while len(ready) < 3:
            chunk = os.read(ready_r, 3 - len(ready))
            require(bool(chunk), "fixture-leaf-ready")
            ready += chunk
        require(set(ready) == {ord("o"), ord("s"), ord("z")}, "fixture-leaf-ready-tokens")
        os.close(ready_r)
        os.write(info_w, json.dumps(leaves).encode() + b"\n")
        require(os.read(command_r, 1) == b"x", "fixture-exit-command")
        os._exit(24)
    except BaseException:
        os._exit(63)

exec_source = r'''
import json, os, sys
expected_fd, result_fd = map(int, sys.argv[1:])
parts = []
while True:
    part = os.read(expected_fd, 4096)
    if not part:
        break
    parts.append(part)
expected = b"".join(parts)
with open("/proc/self/environ", "rb") as f:
    actual = f.read()
mapped = b"\0".join(k + b"=" + v for k, v in os.environb.items()) + b"\0"
result = {"equal": actual == expected, "expected_length": len(expected), "actual_length": len(actual),
          "startup_mapping_equal": mapped == actual, "startup_mapping_length": len(mapped)}
os.write(result_fd, json.dumps(result).encode())
os._exit(0 if result["equal"] else 64)
'''

def environment_exec(initial):
    expected_r, expected_w = pipe()
    result_r, result_w = pipe()
    # This synthetic environment is much smaller than a pipe's minimum capacity.
    require(len(initial) < 4096, "synthetic-environment-size")
    require(os.write(expected_w, initial) == len(initial), "exec-environment-input-write")
    close_fd(expected_w)
    pid = os.fork()
    if pid == 0:
        try:
            channel.close()
            redirect_stdio_to_devnull()
            close_fd(result_r)
            os.set_inheritable(expected_r, True)
            os.set_inheritable(result_w, True)
            for sig in (signal.SIGALRM, signal.SIGTERM, signal.SIGINT):
                signal.signal(sig, signal.SIG_DFL)
            signal.alarm(10)
            argv = [os.fsencode(sys.executable), b"-I", b"-S", b"-B", b"-c", exec_source.encode(),
                    str(expected_r).encode(), str(result_w).encode()]
            require(initial.endswith(b"\0"), "initial-environment-nul")
            entries = initial[:-1].split(b"\0")
            args = (ctypes.c_char_p * (len(argv) + 1))(*argv, None)
            envp = (ctypes.c_char_p * (len(entries) + 1))(*entries, None)
            libc.execve.argtypes = [ctypes.c_char_p, ctypes.POINTER(ctypes.c_char_p), ctypes.POINTER(ctypes.c_char_p)]
            libc.execve.restype = ctypes.c_int
            libc.execve(argv[0], args, envp)
            os._exit(65)
        except BaseException:
            os._exit(66)
    possible_children.add(pid)
    close_fd(expected_r)
    close_fd(result_w)
    chunks = []
    while True:
        chunk = os.read(result_r, 4096)
        if not chunk:
            break
        chunks.append(chunk)
    close_fd(result_r)
    waited, status = os.waitpid(pid, 0)
    report["reaped"].append({"pid": waited, "status": status, "role": "exec-environment"})
    require(os.waitstatus_to_exitcode(status) == 0, "real-exec-environment-child-status")
    result = json.loads(b"".join(chunks))
    result["pid"] = pid
    require(result["equal"] and result["actual_length"] == len(initial), "real-exec-environment-byte-equality")
    return result

def cleanup():
    # This isolated process has no unowned children. Never enumerate the machine table.
    # waitpid(pid, WNOHANG) proves direct ownership before a signal, even if proc reads fail.
    signal.alarm(12)
    sent = set()
    reader_failed = False
    while True:
        try:
            possible_children.update(children(self_pid)[2])
        except BaseException as exc:
            if not reader_failed:
                fail(exc, "cleanup-owned-children-readable")
                reader_failed = True
        for pid in list(possible_children):
            require(isinstance(pid, int) and pid > 1 and pid != self_pid, "cleanup-owned-pid")
            try:
                waited, status = os.waitpid(pid, os.WNOHANG)
            except ChildProcessError:
                # A known grandchild is not ours to signal until the kernel adopts it.
                continue
            if waited:
                report["reaped"].append({"pid": waited, "status": status, "role": "fixture-cleanup"})
            elif pid not in sent:
                os.kill(pid, signal.SIGKILL)
                sent.add(pid)
                report["signalled"].append({"pid": pid, "signal": "SIGKILL"})
        for fd in list(held_fds):
            close_fd(fd)
        try:
            pid, status = os.waitpid(-1, os.WNOHANG)
        except ChildProcessError as exc:
            require(exc.errno == errno.ECHILD, "cleanup-real-echild-errno")
            report["echild"] = {"observed": True, "errno": exc.errno, "name": errno.errorcode[exc.errno],
                                 "operation": "os.waitpid(-1, os.WNOHANG)"}
            break
        if pid:
            report["reaped"].append({"pid": pid, "status": status, "role": "fixture-cleanup"})
        else:
            time.sleep(0.002)
    _, raw, pids = children(self_pid)
    report["children_after_cleanup"] = {"text": raw.decode("ascii"), "expected": pids}
    require(pids == [], "cleanup-no-owned-children")
    if "adoption" in report:
        statuses = {row["pid"]: row["status"] for row in report["reaped"]}
        killed = {row["pid"] for row in report["signalled"]}
        for kind in ("orphan", "setsid"):
            pid = report["adoption"]["children"][kind]["pid"]
            require(pid in killed and os.waitstatus_to_exitcode(statuses[pid]) == -signal.SIGKILL,
                    "cleanup-killed-and-reaped-" + kind)
        pid = report["adoption"]["children"]["zombie"]["pid"]
        require(os.waitstatus_to_exitcode(statuses[pid]) == 23, "cleanup-reaped-real-zombie")
    snapshot("after-cleanup", [self_pid])
    task_check("after-cleanup")

try:
    report["python"] = {"version": list(sys.version_info[:3]), "version_text": sys.version,
                        "executable": sys.executable, "isolated": sys.flags.isolated, "no_site": sys.flags.no_site}
    require(sys.version_info >= (3, 9), "python-at-least-3.9")
    stage = "ctypes"
    import ctypes
    libc = ctypes.CDLL(None, use_errno=True)
    report["python"]["ctypes"] = True
    uname = os.uname()
    report["kernel"] = {"sysname": uname.sysname, "release": uname.release, "version": uname.version,
                        "machine": uname.machine, "uname_m": uname.machine, "operation": "os.uname()"}
    stage = "initial-environ-readable"
    initial = read_bytes("/proc/self/environ")
    mapped = b"\0".join(k + b"=" + v for k, v in os.environb.items()) + b"\0"
    report["initial_environment"] = {"length": len(initial), "startup_mapping_equal": initial == mapped,
                                      "startup_mapping_length": len(mapped)}
    stage = "unprivileged-identity"
    before_uid = os.geteuid()
    if before_uid == 0:
        # Root containers still exercise prctl as an ordinary uid, not with root's capabilities.
        os.setgroups([])
        os.setgid(65534)
        os.setuid(65534)
    status = read_bytes("/proc/self/status")
    caps = [row.split(b":", 1)[1].strip() for row in status.splitlines() if row.startswith(b"CapEff:")]
    require(len(caps) == 1, "unprivileged-capabilities-readable")
    report["identity"] = {"original_euid": before_uid, "uid": os.getuid(), "euid": os.geteuid(),
                          "gid": os.getgid(), "egid": os.getegid(), "effective_capabilities_zero": int(caps[0], 16) == 0}
    require(os.getuid() != 0 and os.geteuid() != 0 and int(caps[0], 16) == 0, "unprivileged-prctl-caller")
    stage = "prctl-set-child-subreaper"
    ctypes.set_errno(0)
    answer = libc.prctl(36, 1, 0, 0, 0)
    saved_errno = ctypes.get_errno()
    report["prctl"] = {"operation": "PR_SET_CHILD_SUBREAPER", "option": 36, "return": answer,
                       "errno": saved_errno, "errno_name": errno.errorcode.get(saved_errno, "OK")}
    require(answer == 0, "prctl-set-child-subreaper")
    value = ctypes.c_int(0)
    ctypes.set_errno(0)
    answer = libc.prctl(37, ctypes.byref(value), 0, 0, 0)
    report["prctl_get"] = {"return": answer, "errno": ctypes.get_errno(), "value": value.value}
    require(answer == 0 and value.value == 1, "prctl-get-child-subreaper")
    stage = "owned-children-readable"
    path, raw, pids = children(self_pid)
    report["children_prerequisite"] = {"path": path, "text": raw.decode("ascii"), "expected": pids}
    require(pids == [], "isolated-python-starts-with-no-children")
    stage = "exactly-one-python-task"
    task_check("initial")
    snapshot("initial", [self_pid])
    stage = "socket-fd-round-trip"
    channel = socket.socket(fileno=3)
    length = struct.unpack("!I", exact(4))[0]
    require(0 < length <= 4096, "socket-fd-challenge-length")
    challenge = json.loads(exact(length))
    require(challenge == {"probe": "socket-fd", "case": sys.argv[1], "payload": "synthetic-round-trip"}, "socket-fd-challenge")
    send_frame({"probe": "echo", "challenge": challenge})
    require(channel.recv(1) == b"", "socket-fd-python-real-eof")
    report["socket"] = {"challenge_equal": True, "python_saw_eof": True, "fd": 3}
    stage = "real-exec-environment"
    report["exec_environment"] = environment_exec(initial)
    stage = "fixture-one-child"
    command_r, command_w = pipe()
    info_r, info_w = pipe()
    life_r, life_w = pipe()
    parent_pid = os.fork()
    if parent_pid == 0:
        for fd in (command_w, info_r, life_w):
            close_fd(fd)
        fixture_parent(command_r, info_w, life_r)
        os._exit(67)
    possible_children.add(parent_pid)
    for fd in (command_r, info_w, life_r):
        close_fd(fd)
    require(line(info_r)["pid"] == parent_pid, "fixture-parent-handshake")
    require(children(self_pid)[2] == [parent_pid], "fixture-exactly-one-child")
    snapshot("one-child", [self_pid, parent_pid])
    os.write(command_w, b"b")
    leaves = line(info_r)
    require(set(leaves) == {"orphan", "setsid", "zombie"}, "fixture-three-owned-leaves")
    require(len(set(leaves.values())) == 3, "fixture-distinct-leaves")
    possible_children.update(leaves.values())
    stage = "fixture-zombie"
    while proc_stat(leaves["zombie"])[1]["state"] != "Z":
        time.sleep(0.002)
    require(set(children(parent_pid)[2]) == set(leaves.values()), "fixture-grandchildren-membership")
    for kind, pid in leaves.items():
        require(proc_stat(pid)[1]["ppid"] == parent_pid, "fixture-original-parent-" + kind)
    session = proc_stat(leaves["setsid"])[1]
    require(session["session"] == leaves["setsid"] and session["pgrp"] == leaves["setsid"], "fixture-real-setsid")
    snapshot("setsid-and-zombie-tree", [self_pid, parent_pid] + list(leaves.values()))
    stage = "orphan-and-setsid-adoption"
    os.write(command_w, b"x")
    waited, status = os.waitpid(parent_pid, 0)
    report["reaped"].append({"pid": waited, "status": status, "role": "fixture-parent"})
    require(os.waitstatus_to_exitcode(status) == 24, "fixture-parent-exit-status")
    while any(proc_stat(pid)[1]["ppid"] != self_pid for pid in leaves.values()):
        time.sleep(0.002)
    require(set(children(self_pid)[2]) == set(leaves.values()), "adoption-owned-children-membership")
    report["adoption"] = {"subreaper_pid": self_pid, "still_live_pid": os.getpid(), "former_parent_pid": parent_pid,
                          "children": {kind: proc_stat(pid)[1] for kind, pid in leaves.items()}}
    require(report["adoption"]["still_live_pid"] == self_pid, "same-live-python-subreaper")
    require(report["adoption"]["children"]["orphan"]["state"] != "Z", "adopted-orphan-still-live")
    require(report["adoption"]["children"]["setsid"]["state"] != "Z", "adopted-setsid-still-live")
    require(report["adoption"]["children"]["zombie"]["state"] == "Z", "adopted-zombie-state")
    snapshot("adopted", [self_pid] + list(leaves.values()))
    task_check("adopted")
except BaseException as exc:
    fail(exc, stage)
finally:
    try:
        cleanup()
    except BaseException as exc:
        fail(exc, "owned-process-cleanup")
    signal.alarm(0)

report["ok"] = not report["failures"]
try:
    if channel is None:
        channel = socket.socket(fileno=3)
    channel.settimeout(3)
    send_frame({"probe": "evidence", "evidence": report})
    if not report.get("socket", {}).get("python_saw_eof"):
        # An early failed prerequisite still drains the diagnostic challenge before close.
        while channel.recv(4096):
            pass
    channel.shutdown(socket.SHUT_WR)
    channel.close()
except BaseException as exc:
    # No raw exception or environment bytes are printed, including on transport failure.
    os._exit(69)
os._exit(0 if report["ok"] else 1)
`;

type NamedFailure = { name: string; stage?: string; exception?: string; errno?: number | null; code?: string };
type Evidence = {
  ok: boolean;
  failures: NamedFailure[];
  fixtures: unknown[];
  socket?: { challenge_equal: boolean; python_saw_eof: boolean; fd: number };
  [key: string]: unknown;
};
type CaseRecord = {
  name: string;
  failures: NamedFailure[];
  channel: { bun_write_drained: boolean; bun_saw_eof: boolean; frame_count: number };
  files: { sent: string; received: string };
  python_exit?: number;
  stdout_length?: number;
  stderr_length?: number;
  evidence?: Evidence;
};

function need(value: unknown, name: string): asserts value {
  if (!value) throw new Error(name);
}

// Same ordered PATH walk and realpath-based mise exclusion as hostTool. The diagnostic
// has no package dependency and never executes a mise shim with the pod's environment.
function pythonProgram(): string {
  for (const directory of (process.env.PATH ?? "").split(delimiter)) {
    if (!directory) continue;
    const candidate = resolve(directory, "python3");
    try {
      accessSync(candidate, constants.X_OK);
      if (!statSync(candidate).isFile()) continue;
      const real = realpathSync(candidate);
      if (basename(real) === "mise") continue;
      return real;
    } catch {
      // A missing/non-executable PATH entry is not an interpreter.
    }
  }
  throw new Error("python3-real-interpreter-missing");
}

async function oneCase(python: string, name: string, locale: Record<string, string>, out: string): Promise<CaseRecord> {
  const record: CaseRecord = {
    name, failures: [], channel: { bun_write_drained: false, bun_saw_eof: false, frame_count: 0 },
    files: { sent: `frames-${name}-bun-to-python.bin`, received: `frames-${name}-python-to-bun.bin` },
  };
  const body = Buffer.from(JSON.stringify({ probe: "socket-fd", case: name, payload: "synthetic-round-trip" }));
  const sent = Buffer.alloc(4 + body.length);
  sent.writeUInt32BE(body.length);
  body.copy(sent, 4);
  const received: Buffer[] = [];
  let child: Bun.Subprocess<"ignore", "pipe", "pipe"> | undefined;
  let connection: Socket | undefined;
  let timer: NodeJS.Timeout | undefined;
  let emergency: NodeJS.Timeout | undefined;
  try {
    // This is the entire environment of Python and its exec child; pod credentials are absent.
    child = Bun.spawn([python, "-I", "-S", "-B", "-c", pythonSource, name], {
      cwd: out,
      env: { HOME: out, TMPDIR: out, PATH: "/usr/bin:/bin", PROBE_SYNTHETIC: "not-a-credential", ...locale },
      stdio: ["ignore", "pipe", "pipe", "socket-fd"],
    });
    const stdout = new Response(child.stdout as ReadableStream).arrayBuffer();
    const stderr = new Response(child.stderr as ReadableStream).arrayBuffer();
    const fd = child.stdio[3];
    need(typeof fd === "number" && fd >= 0, "bun-spawn-stdio3-socket-fd-numeric");
    // Socket owns the numeric fd and closes it, including on the error path.
    // Node's last connect overload is string; bridge its missing Bun fd-only option type.
    connection = connect({ fd, allowHalfOpen: true } as unknown as Parameters<typeof connect>[0]);
    const stream = connection;
    let pending = Buffer.alloc(0);
    const frames: Record<string, unknown>[] = [];
    let receivedLength = 0;
    const echo = Promise.withResolvers<void>();
    const ended = Promise.withResolvers<void>();
    const deadline = Promise.withResolvers<never>();
    timer = setTimeout(() => deadline.reject(new Error("python-diagnostic-deadline")), 30000);
    stream.on("error", (error) => ended.reject(Object.assign(new Error("socket-fd-node-socket-error"),
      { code: (error as NodeJS.ErrnoException)?.code ?? "" })));
    stream.on("data", (chunk: Buffer) => {
      try {
        received.push(Buffer.from(chunk));
        receivedLength += chunk.length;
        pending = Buffer.concat([pending, chunk]);
        need(receivedLength <= 131072, "socket-fd-diagnostic-size");
        while (pending.length >= 4) {
          const size = pending.readUInt32BE(0);
          need(size > 0 && size <= 65536, "socket-fd-frame-length");
          if (pending.length < size + 4) break;
          const frame = JSON.parse(pending.subarray(4, size + 4).toString("utf8"));
          need(frame !== null && typeof frame === "object" && !Array.isArray(frame), "socket-fd-json-object");
          frames.push(frame);
          pending = pending.subarray(size + 4);
          record.channel.frame_count = frames.length;
          if (frame.probe === "echo") echo.resolve();
          else if (frame.probe === "evidence") {
            record.evidence = frame.evidence as Evidence;
            // A failed prerequisite can precede the challenge/echo exchange.
            if (!record.evidence.ok) echo.resolve();
          } else throw new Error("socket-fd-unexpected-probe-frame");
        }
      } catch (error) {
        ended.reject(error instanceof Error && error.message.startsWith("socket-fd-")
          ? error : new Error("socket-fd-frame-observation"));
      }
    });
    stream.once("end", () => {
      record.channel.bun_saw_eof = true;
      if (pending.length !== 0) ended.reject(new Error("socket-fd-eof-with-truncated-frame"));
      else ended.resolve();
    });
    stream.once("close", () => {
      if (!record.channel.bun_saw_eof) ended.reject(new Error("socket-fd-close-without-eof"));
    });
    // Listen to the rejection immediately, including failures before the echo arrives.
    const work = (async () => {
      const written = Promise.withResolvers<void>();
      stream.write(sent, (error) => {
        if (error) written.reject(Object.assign(new Error("socket-fd-challenge-write"),
          { code: (error as NodeJS.ErrnoException)?.code ?? "" }));
        else { record.channel.bun_write_drained = true; written.resolve(); }
      });
      await written.promise;
      await echo.promise;
      stream.end();
      await ended.promise;
      const [exit, output, errors] = await Promise.all([child!.exited, stdout, stderr]);
      record.python_exit = exit;
      record.stdout_length = output.byteLength;
      record.stderr_length = errors.byteLength;
      need(record.evidence, "python-evidence-frame-missing");
      need(record.evidence.ok, "python-prerequisite-failure");
      need(exit === 0, "python-diagnostic-exit");
      need(output.byteLength === 0, "python-unexpected-stdout");
      need(errors.byteLength === 0, "python-unexpected-stderr");
      need(record.channel.bun_saw_eof, "socket-fd-bun-real-eof");
      need(frames.length === 2 && frames[0]?.probe === "echo" && frames[1]?.probe === "evidence", "socket-fd-two-diagnostic-frames");
      need(JSON.stringify(frames[0].challenge) === body.toString("utf8"), "socket-fd-round-trip-equality");
      need(record.evidence.socket?.python_saw_eof, "socket-fd-python-real-eof");
    })();
    await Promise.race([work, ended.promise.then(() => work), deadline.promise]);
  } catch (error) {
    const message = error instanceof Error ? error.message : "diagnostic-exception";
    // Only locally assigned diagnostic names are printed, never raw spawn exceptions.
    record.failures.push({
      name: /^(socket-fd-|bun-spawn-|python-)[a-z0-9-]+$/.test(message) ? message : "bun-diagnostic-exception",
      code: (error as NodeJS.ErrnoException)?.code ?? "",
    });
  } finally {
    clearTimeout(timer);
    if (child && child.exitCode === null) {
      connection?.end();
      child.kill("SIGTERM");
      emergency = setTimeout(() => {
        record.failures.push({ name: "python-cleanup-emergency-sigkill" });
        child!.kill("SIGKILL");
      }, 14000);
      record.python_exit = await child.exited;
    }
    clearTimeout(emergency);
    connection?.destroy();
    if (record.evidence?.failures) record.failures.push(...record.evidence.failures);
    await writeFile(join(out, record.files.sent), sent, { flag: "wx" });
    await writeFile(join(out, record.files.received), Buffer.concat(received), { flag: "wx" });
  }
  return record;
}

export async function runProbe(place: string, output: string): Promise<void> {
  need(process.platform === "linux", "linux-kernel-required");
  need(/^[a-z0-9][a-z0-9-]*$/.test(place), "place-label-required");
  need(isAbsolute(output), "absolute-output-scratch-directory-required");
  const out = resolve(output);
  await mkdir(out, { recursive: true });
  const result: { schema: string; place: string; recorded_at: string; bun_version: string; architecture: string;
    command: string[]; parameters: { place: string; out: string }; ok: boolean; failures: NamedFailure[]; cases: CaseRecord[] } = {
    schema: "subreaper-prerequisite-probe/v1", place, recorded_at: new Date().toISOString(),
    bun_version: Bun.version, architecture: process.arch,
    command: [...Bun.argv], parameters: { place, out },
    ok: false, failures: [], cases: [],
  };
  try {
    const python = pythonProgram();
    // Missing locale, explicit LC_CTYPE=C (coercion), and LC_ALL=C (UTF-8 startup mode).
    for (const [name, locale] of [
      ["locale-unset", {}], ["locale-ctype-c", { LANG: "C", LC_CTYPE: "C" }],
      ["locale-all-c", { LANG: "C", LC_ALL: "C" }],
    ] as [string, Record<string, string>][]) {
      const item = await oneCase(python, name, locale, out);
      result.cases.push(item);
      result.failures.push(...item.failures.map((failure) => ({ ...failure, name: `${name}:${failure.name}` })));
      if (item.failures.length) break;
    }
  } catch (error) {
    result.failures.push({ name: error instanceof Error && error.message === "python3-real-interpreter-missing"
      ? error.message : "probe-output-or-launch-failure" });
  }
  result.ok = result.failures.length === 0 && result.cases.length === 3;
  const fixtureLines = [JSON.stringify({ schema: "subreaper-proc-fixtures/v1", place, command: result.command,
    capture: 'Python open(path, "rb").read(); only this diagnostic and its owned tree' })];
  for (const item of result.cases) {
    for (const fixture of item.evidence?.fixtures ?? []) fixtureLines.push(JSON.stringify({ case: item.name, fixture }));
  }
  await writeFile(join(out, `fixture-proc-${place}.txt`), fixtureLines.join("\n") + "\n", { flag: "wx" });
  await writeFile(join(out, `result-${place}.json`), JSON.stringify(result, null, 2) + "\n", { flag: "wx" });
  // Full evidence survives a Bazel console even where no output artifact is uploaded.
  console.log(`SUBREAPER_PROBE_RESULT ${JSON.stringify(result)}`);
  need(result.ok, result.failures.map((failure) => failure.name).join(",") || "probe-incomplete");
}
// END IDENTICAL PROBE BODY

import { test } from "bun:test";

test("subreaper prerequisite probe records real kernel prerequisites and owned cleanup", async () => {
  const base = process.env.TEST_UNDECLARED_OUTPUTS_DIR ?? "/legion/scratch/tmp";
  need(isAbsolute(base), "absolute-test-output-scratch-directory-required");
  await runProbe("bazel-ci", join(base, `subreaper-probe-${process.pid}-${Date.now()}`));
});
