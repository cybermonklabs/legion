# Observe only this fixture's own child tree. No attach to existing processes.
import ctypes, errno, os, signal, sys
libc = ctypes.CDLL(None, use_errno=True)
def ptrace(op, pid, data=0):
    if libc.ptrace(op, pid, 0, data) == -1:
        code = ctypes.get_errno()
        raise OSError(code, 'UNKNOWN process observation: ' + os.strerror(code))

def require(cond, why):
    if not cond:
        raise RuntimeError('UNKNOWN process observation: ' + why)

class Tasks:
    # A thread can be killed while its first SIGSTOP and its parent's
    # creation event are both pending. Account for the two wait queues
    # separately. No exit or failed continue suffices without its pair.
    def __init__(self, root):
        self.live = {root}
        self.stopped = set()
        self.ended = set()
        self.disappearing = set()
        self.starts = 1
        self.exits = 0

    def created(self, pid):
        require(pid > 0 and pid not in self.live, 'duplicate creation %d' % pid)
        self.starts += 1
        if pid in self.ended:
            self.ended.remove(pid)
            return False
        self.live.add(pid)
        if pid in self.stopped:
            self.stopped.remove(pid)
            return True
        return False

    def exited(self, pid):
        require(pid not in self.ended, 'duplicate unpaired exit %d' % pid)
        self.exits += 1
        if pid in self.live:
            self.live.remove(pid)
            self.disappearing.discard(pid)
        else:
            self.stopped.discard(pid)
            self.ended.add(pid)

    def resume(self, pid, sig=0, request=ptrace):
        require(pid in self.live and pid not in self.disappearing, 'invalid continue %d' % pid)
        try:
            request(24, pid, sig)  # PTRACE_SYSCALL
        except ProcessLookupError as exc:
            if exc.errno != errno.ESRCH:
                raise
            # Restarting a traced syscall can lose a race to group exit. Only an observed
            # terminal wait status for this exact task resolves that race.
            self.disappearing.add(pid)

    def complete(self):
        require(not (self.live or self.stopped or self.ended or self.disappearing) and self.starts == self.exits,
                'unpaired lifecycle: live=%r initial=%r exits=%r lost=%r' %
                (self.live, self.stopped, self.ended, self.disappearing))


# Linux can kill a thread reporting a clone before its PTRACE_EVENT_CLONE
# reaches the parent tracer. Hold exit_group while the kernel is creating
# a task. Every start still needs the kernel's creation event and a wait.
class Births:
    def __init__(self):
        self.creating = set()
        self.exiting = set()
        self.deferred = 0
        self.calls = 0

    def syscall(self, pid, nr):
        if nr in (56, 57, 58, 435):  # x86-64 clone, fork, vfork, clone3
            self.creating.add(pid)
            self.calls += 1
        elif nr == 231 and self.creating:  # exit_group
            self.exiting.add(pid)
            self.deferred += 1
            return False
        return True

    def settled(self, pid, resume):
        self.creating.discard(pid)
        self.exiting.discard(pid)
        if not self.creating:
            while self.exiting:
                resume(self.exiting.pop())

    def observe(self, pid, tasks):
        # PTRACE_GET_SYSCALL_INFO exposes the operation and architecture
        # before the syscall number. Never save arguments or return buffers.
        info = (ctypes.c_uint64 * 4)()
        n = libc.ptrace(0x420e, pid, ctypes.sizeof(info), ctypes.byref(info))
        if n == -1 and ctypes.get_errno() == errno.ESRCH:
            # The kernel can already be terminating this thread. As for a
            # failed resume, require a terminal wait for this exact live PID.
            # Do not restart it or accept any further nonterminal stop.
            require(pid in tasks.live, 'syscall of an untracked task')
            tasks.disappearing.add(pid)
            return False
        require(n >= 24 and (info[0] >> 32) == 0xc000003e,
                'expected an x86-64 syscall stop: pid=%d size=%d arch=%x errno=%d' %
                (pid, n, info[0] >> 32, ctypes.get_errno()))
        op = info[0] & 255
        if op == 2:
            self.settled(pid, tasks.resume)  # a failed clone sends no creation event
            return True
        require(op == 1 and n >= 32, 'missing syscall entry')
        return self.syscall(pid, info[3])

def check_ordering():
    births, resumed = Births(), []
    require(births.syscall(1, 435) and births.syscall(2, 56), 'clone entry')
    require(not births.syscall(3, 231), 'group exit overtook creation')
    births.settled(1, resumed.append)
    require(not resumed, 'group exit released too soon')
    births.settled(2, resumed.append)
    require(resumed == [3], 'group exit never released')
    def disappeared(*_):
        raise ProcessLookupError(errno.ESRCH, 'task exiting')
    tasks = Tasks(1)
    tasks.stopped.add(2)
    tasks.exited(2)
    tasks.exited(1)
    try:
        tasks.complete()
    except RuntimeError:
        pass
    else:
        raise RuntimeError('unmatched child exit accepted')
    require(not tasks.created(2), 'resumed an already dead child')
    tasks.complete()
    tasks = Tasks(1)
    tasks.resume(1, request=disappeared)
    try:
        tasks.complete()
    except RuntimeError:
        pass
    else:
        raise RuntimeError('missing wait after ESRCH accepted')
    tasks.exited(1)
    tasks.complete()

def observe(argv):
    child = os.fork()
    if not child:
        ptrace(0, 0) # PTRACE_TRACEME
        os.execv(argv[0], argv)
    pid, status = os.waitpid(child, 0)
    require(os.WIFSTOPPED(status) and os.WSTOPSIG(status)==signal.SIGTRAP, 'initial exec')
    # Follow forks, vforks, clones and execs continuously until every child exits.
    ptrace(0x4200, pid, 1|2|4|8|16|0x100000)  # TRACESYSGOOD and EXITKILL
    births = Births()
    trace, tasks, end = [], Tasks(pid), None
    def read_exec(pid):
        with open('/proc/%d/cmdline' % pid,'rb') as f:
            args = f.read().rstrip(b'\0').split(b'\0')
        require(bool(args[0]), 'empty exec record')
        # Record the executable class and PID only. Never save the argument list.
        base = os.path.basename(args[0])
        if args[1:] == [b'begin-architect-delivery', os.fsencode(issue)]:
            kind = 'begin'
        elif len(args)==3 and args[1]==b'completed-architect-answer':
            trace.append(('answered',int(args[2])))
            return
        elif (b'worker-shim' in args or b'worker-launcher' in args or base == b'worker-shim' or
              base == b'tmux' and (not served or any(command in args for command in
                  (b'new-session', b'new-window', b'split-window', b'respawn-pane')))):
            kind = 'worker'
        elif len(args) > 1 and args[1] == b'answer-relay':
            kind = 'relay'
        elif b'--mode' in args and b'rpc' in args:
            kind = 'rpc'
        else:
            kind = 'other'
        trace.append((kind,pid))
    read_exec(pid)
    tasks.resume(pid)
    while tasks.live:
        pid, status = os.waitpid(-1, 0x40000000)
        if not os.WIFSTOPPED(status):
            require(os.WIFEXITED(status) or os.WIFSIGNALED(status), 'missing terminal status %d' % pid)
            tasks.exited(pid)
            births.settled(pid, tasks.resume)
            if pid == child:
                end = os.waitstatus_to_exitcode(status)
            continue
        event, sig = status >> 16, os.WSTOPSIG(status)
        if pid not in tasks.live:
            require(sig == signal.SIGSTOP and not event and pid not in tasks.stopped and pid not in tasks.ended,
                    'unpaired stop pid=%d signal=%d event=%d' % (pid, sig, event))
            tasks.stopped.add(pid)
            continue
        require(pid not in tasks.disappearing, 'nonterminal stop after failed continue %d' % pid)
        if sig == (signal.SIGTRAP | 0x80) and not event:
            if births.observe(pid, tasks):
                tasks.resume(pid)
            continue
        if event in (1,2,3):
            new = ctypes.c_ulong()
            ptrace(0x4201, pid, ctypes.byref(new))
            if tasks.created(new.value):
                tasks.resume(new.value)
            births.settled(pid, tasks.resume)
        elif event == 4:
            read_exec(pid)
        elif event:
            raise RuntimeError('UNKNOWN process event %d' % event)
        tasks.resume(pid, 0 if event or sig==signal.SIGSTOP else sig)
    tasks.complete()
    require(not births.creating and not births.exiting, 'unfinished clone or group exit')
    print('A04 %s creation syscalls=%d deferred exits=%d' % (issue, births.calls, births.deferred),flush=True)
    print('A04 %s task starts=%d terminal waits=%d' % (issue,tasks.starts,tasks.exits),flush=True)
    require(end==0, 'traced fixture exit %s' % end)
    return trace

def audit(trace, answers):
    require(trace and trace[0][0]=='begin', 'missing delivery boundary')
    completed = [p for k,p in trace if k=='answered']
    rpc = {p for k,p in trace if k=='rpc'}
    require(len(completed) == answers and len(set(completed)) == len(completed) and
            set(completed) <= rpc, 'missing answer RPC process: %r' % trace)
    if rpc != set(completed):
        raise ValueError('another RPC process started: %r' % trace)
    if any(k=='worker' for k,p in trace):
        raise ValueError('worker started')
    return len(rpc)

served = sys.argv[1] in ('--served', '--served-disabled')
expected_answers = {'--served': 2, '--served-disabled': 0}.get(sys.argv[1], 1)
issue = 'parked-architect' if served else sys.argv[1]
check_ordering()
control = observe(['/bin/bash', '-c',
                   '/bin/true begin-architect-delivery "$1"; (exec -a tmux /bin/true new-window) & wait',
                   'fixture-control', issue])
require(len(control) >= 3 and control[1][0] == 'begin', 'missing descendant control boundary')
try:
    audit(control[1:], 0)
except ValueError as exc:
    require(str(exc) == 'worker started', 'unexpected descendant control refusal')
    workers = [pid for kind, pid in control[1:] if kind == 'worker']
    require(len(workers) == 1 and workers[0] != control[0][1], 'control did not observe one descendant worker')
    print('A04 %s process short-lived start rejected pid=%d' % (issue,workers[0]),flush=True)
else:
    raise RuntimeError('short worker escaped the exec reader')
all_execs = observe(sys.argv[2:])
boundaries = [i for i, (kind,_) in enumerate(all_execs) if kind == 'begin']
require(len(boundaries)==1, 'expected one pre-submission boundary')
trace = all_execs[boundaries[0]:]
try:
    audit([], expected_answers)
except RuntimeError:
    pass
else:
    raise RuntimeError('absent process watch passed')
native_rpc = audit(trace, expected_answers)
print('A04 %s exec classes and PIDs: %r' % (issue,trace),flush=True)
print('A04 %s process execs=%d native_rpc=%d worker starts=0 all descendants exited' % (issue,len(trace),native_rpc),flush=True)
