#!/usr/bin/env python3
"""Run one native checker process. Keep runtime credit and TLC checkpoints across Jobs.

This module selects no model or property. The workflow and quint-check.sh supply the
command, its bound and its semantic key. All durable paths belong to one row mount.
"""
import argparse
import fcntl
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import signal
import subprocess
import sys
import threading
import time


def atomic(path, value):
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    temporary = path.with_name(path.name + ".new")
    with temporary.open("w") as stream:
        json.dump(value, stream)
        stream.flush()
        os.fsync(stream.fileno())
    os.replace(temporary, path)


def load(path, default=None):
    try:
        return json.loads(Path(path).read_text())
    except FileNotFoundError:
        return default


def publish_checkpoint(directory, source, state, states=None):
    """Publish a complete stopped-checker generation before retiring its predecessor."""
    directory, source = Path(directory), Path(source)
    previous = state.get("Generation", 0)
    generation = previous + 1
    target = directory / ("g" + str(generation))
    if target.exists():
        shutil.rmtree(target)  # An interrupted copy, never the generation the manifest names.
    shutil.copytree(source, target / source.name)
    next_state = {"Generation": generation, "Run": source.name, "States": states}
    atomic(directory / "checkpoint.json", next_state)
    state.update(next_state)
    if previous:
        try:
            shutil.rmtree(directory / ("g" + str(previous)))
        except OSError as error:
            print("model-process: cannot remove previous checkpoint: " + str(error), file=sys.stderr)
    return next_state


def recover_checkpoint(directory, meta, state):
    run, generation = state.get("Run", ""), state.get("Generation", 0)
    if not run:
        return []
    if Path(run).name != run or run in (".", "..") or not isinstance(generation, int) or generation < 1:
        raise ValueError("invalid checkpoint generation or run directory")
    target = Path(meta) / run
    shutil.copytree(Path(directory) / ("g" + str(generation)) / run, target)
    return ["-recover", str(target)]


def remove_generations(directory):
    """Remove checkpoint generations after a durable done receipt. A failure is a diagnostic alone."""
    try:
        generations = [path for path in Path(directory).iterdir() if path.is_dir() and re.fullmatch(r"g[0-9]+", path.name)]
    except OSError as error:
        print("model-process: cannot list checkpoints: " + str(error), file=sys.stderr)
        return
    for generation in generations:
        try:
            shutil.rmtree(generation)
        except OSError as error:
            print("model-process: cannot remove checkpoint: " + str(error), file=sys.stderr)


class Credit:
    """An unclosed epoch spends its prepaid credit, not an unrecorded wall time."""

    def __init__(self, directory, bound, beat=60, slice_seconds=600):
        self.directory = Path(directory)
        self.bound = bound
        self.beat = beat
        self.slice = slice_seconds
        self.measured = 0.0
        self.charged = 0.0
        self.next = 1
        opening = load(self.directory / "legacy.json")
        epochs = sorted(p for p in self.directory.glob("e*") if re.fullmatch(r"e[1-9][0-9]*", p.name))
        if epochs and opening is None:
            raise ValueError("ledger has epochs but no opening balance")
        if opening:
            self.measured = self.charged = self.nonnegative(opening["Elapsed"]) / 1e9
        for epoch in epochs:
            self.next = max(self.next, int(epoch.name[1:]) + 1)
            closed = load(epoch / "closed.json")
            if closed is not None:
                elapsed = self.nonnegative(closed["Elapsed"]) / 1e9
                self.measured += elapsed
                self.charged += elapsed
            else:
                credit = load(epoch / "credit.json", {"Credit": 0})
                self.charged += self.nonnegative(credit["Credit"]) / 1e9
        self.charged = min(self.bound, self.charged)
        self.remaining = max(0, self.bound - self.charged)
        self.lock = threading.Lock()
        self.stopped = threading.Event()
        self.expired = False
        self.ack = 0.0
        self.issued = 0.0
        self.epoch = None
        self.exhausted = False

    @staticmethod
    def nonnegative(value):
        if not isinstance(value, (int, float)) or value < 0:
            raise ValueError("ledger contains a negative or invalid duration")
        return value

    def open(self):
        if not (self.directory / "legacy.json").exists():
            atomic(self.directory / "legacy.json", {"Elapsed": round(self.measured * 1e9)})
        self.epoch = self.directory / ("e" + str(self.next))
        self.epoch.mkdir()
        self.started = time.monotonic()
        self.issued = min(self.slice, self.remaining)
        atomic(self.epoch / "credit.json", {"Credit": round(self.issued * 1e9)})
        self.ack = self.issued
        # The first write also spends credit. A late acknowledgement cannot revive it. Losing the
        # whole remaining bound exhausts the row; losing one slice of it is a stall.
        if time.monotonic() >= self.started + self.ack - 0.1:
            self.expired = True
            self.exhausted = self.ack >= self.remaining
            raise TimeoutError("ledger could not acknowledge initial runtime credit")
        self.renewal = threading.Thread(target=self.renew, daemon=True)
        self.renewal.start()

    def renew(self):
        while not self.stopped.wait(self.beat):
            with self.lock:
                if self.expired or self.ack == self.remaining:
                    return
                if time.monotonic() >= self.started + self.ack - 0.1:
                    self.expired = True
                    return
                credit = min(time.monotonic() - self.started + self.slice, self.remaining)
                self.issued = credit
            try:
                atomic(self.epoch / "credit.json", {"Credit": round(credit * 1e9)})
            except OSError:
                return
            with self.lock:
                if self.stopped.is_set() or self.expired:
                    return
                if time.monotonic() >= self.started + self.ack - 0.1:
                    self.expired = True
                    return
                self.ack = credit

    def deadline(self):
        with self.lock:
            return self.started + self.ack - 0.1

    def close(self):
        self.stopped.set()
        elapsed = time.monotonic() - self.started
        # A late credit write is confined to this epoch. closed.json always wins.
        atomic(self.epoch / "closed.json", {"Elapsed": round(elapsed * 1e9)})
        return elapsed


def process(options):
    """Supervise one checker process and close the row's lock file on every return."""
    held = []
    try:
        return supervise(options, held)
    finally:
        for stream in held:
            stream.close()


def supervise(options, held):
    store = os.environ.get("MODEL_CHECKPOINT_DIR", "")
    phase = os.environ.get("MODEL_PHASE", "command")
    identity = os.environ.get("MODEL_STEP_ID", "")
    bound = options.timeout
    cache = os.environ.get("MODEL_CACHE_KEY", "")
    if cache and not store:
        store = str(Path(os.environ.get("RUNNER_TEMP", os.environ.get("TMPDIR", "/tmp"))) / "model-translations")
        identity = cache
    directory = None
    credit = None
    if store:
        if not identity or bound <= 0:
            raise ValueError("a durable process needs MODEL_STEP_ID and a positive timeout")
        key_text = (cache + "\0" + phase) if cache else identity + "\0" + os.environ.get("MODEL_SOURCE_KEY", "") + "\0" + phase
        if options.tlc_main:
            main_file = Path(options.tlc_main)
            for source in sorted(main_file.parent.glob("*.tla")) + sorted(main_file.parent.glob("*.cfg")):
                key_text += "\0" + source.name + "\0" + hashlib.sha256(source.read_bytes()).hexdigest()
        key = hashlib.sha256(key_text.encode()).hexdigest()[:32]
        directory = Path(store) / "checks" / key
        directory.mkdir(parents=True, exist_ok=True)
        lock = (directory / "lock").open("a")
        held.append(lock)
        fcntl.flock(lock, fcntl.LOCK_EX)
        done = load(directory / "done.json")
        if done is not None:
            for name in options.save:
                saved = directory / "files" / Path(name).name
                if saved.exists():
                    shutil.copyfile(saved, name)
            stdout = directory / "stdout"
            if stdout.exists():
                with stdout.open("rb") as stream:
                    shutil.copyfileobj(stream, sys.stdout.buffer)
            stderr = directory / "stderr"
            if stderr.exists():
                with stderr.open("rb") as stream:
                    shutil.copyfileobj(stream, sys.stderr.buffer)
            atomic(options.result, done)
            # A copy that a stop left in flight can leave generations behind. The receipt stays as it is.
            remove_generations(directory)
            return done["code"]
        credit = Credit(directory / "ledger", bound)
        if credit.remaining <= 0:
            result = {"code": 124, "reason": "timeout", "elapsed": credit.measured, "charged": credit.charged}
            atomic(directory / "done.json", result)
            atomic(options.result, result)
            return 124
    remaining = credit.remaining if credit else bound
    job_end = float(os.environ.get("MODEL_DEADLINE", "0"))
    # Non-TLC commands cannot resume halfway. Never start one without room for its unused bound.
    if job_end and not options.tlc_meta and time.time() + remaining + 60 >= job_end:
        atomic(options.result, {"code": 125, "reason": "continues", "elapsed": 0})
        return 125
    command = options.command
    if command and command[0] == "--":
        command = command[1:]
    if not command:
        raise ValueError("no command")
    state = load(directory / "checkpoint.json", {}) if directory else {}
    if options.tlc_meta:
        command += ["-checkpoint", "60"]
        if state.get("Run"):
            command += recover_checkpoint(directory, options.tlc_meta, state)
        command += ["-metadir", options.tlc_meta, options.tlc_main]
    interrupted = threading.Event()
    finished = threading.Event()
    stderr_finished = threading.Event()
    copying = threading.Lock()
    stopping = threading.Event()
    longest = [0.0]
    distinct = [None]
    stdout_path = Path(options.result).with_suffix(".stdout")
    stdout_path.parent.mkdir(parents=True, exist_ok=True)
    stderr_path = Path(options.result).with_suffix(".stderr")
    child = None
    previous = {}

    def kill():
        if child is None:
            return
        try:
            os.killpg(child.pid, signal.SIGKILL)
        except ProcessLookupError:
            pass

    def publish(run):
        began = time.monotonic()
        try:
            with copying:
                # Once the run stops, no new generation starts. One already copying may finish.
                if stopping.is_set():
                    return False
                os.killpg(child.pid, signal.SIGSTOP)
                publish_checkpoint(directory, Path(options.tlc_meta) / run, state, distinct[0])
                return True
        except (OSError, shutil.Error) as error:
            print("model-process: checkpoint copy failed: " + str(error), file=sys.stderr)
            return False
        finally:
            longest[0] = max(longest[0], time.monotonic() - began)
            try:
                os.killpg(child.pid, signal.SIGCONT)
            except ProcessLookupError:
                pass

    def read_output():
        run = ""
        await_progress = False
        # Each reader owns its pipe and closes it, also after a stop leaves it running.
        with stdout_path.open("wb") as log, child.stdout:
            for line in iter(child.stdout.readline, b""):
                log.write(line)
                log.flush()
                sys.stdout.buffer.write(line)
                sys.stdout.buffer.flush()
                text = line.decode(errors="replace").strip()
                match = re.search(r"([0-9][0-9,]*) distinct states found", text)
                if match:
                    distinct[0] = int(match[1].replace(",", ""))
                if await_progress:
                    await_progress = False
                    if text.startswith("Progress(") and match:
                        state["States"] = distinct[0]
                        atomic(directory / "checkpoint.json", state)
                if text.startswith("Checkpointing of run "):
                    run = Path(text[len("Checkpointing of run "):]).name
                if directory and options.tlc_meta and run and text.startswith("Checkpointing completed at ("):
                    await_progress = publish(run)
        finished.set()

    def read_errors():
        with stderr_path.open("wb") as log, child.stderr:
            for data in iter(lambda: child.stderr.read(8192), b""):
                log.write(data)
                sys.stderr.buffer.write(data)
                sys.stderr.buffer.flush()
        stderr_finished.set()

    reader = error_reader = None
    started = time.monotonic()
    try:
        if credit:
            credit.open()
        started = time.monotonic()
        child = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.PIPE, start_new_session=True)
        for sig in (signal.SIGINT, signal.SIGTERM):
            previous[sig] = signal.signal(sig, lambda _s, _f: interrupted.set())
        thread = threading.Thread(target=read_output, name="model-process-stdout", daemon=True)
        thread.start()
        reader = thread
        thread = threading.Thread(target=read_errors, name="model-process-stderr", daemon=True)
        thread.start()
        error_reader = thread
    except (OSError, ValueError, RuntimeError) as error:
        # A checker that never started spends the measured time, not the epoch's prepaid credit.
        # A lost whole remaining bound is a terminal timeout; a lost slice is a ledger stall that a
        # later Job resumes with the unused bound of the same row.
        if credit and credit.exhausted:
            reason, code = "timeout", 124
        elif credit and credit.expired:
            reason, code = "ledger", 125
        else:
            reason, code = "infrastructure", 125
        kill()
        if child is not None:
            # A started reader closes its own pipe. Reap the killed child.
            if reader is None:
                child.stdout.close()
            if error_reader is None:
                child.stderr.close()
            child.wait()
        for sig, handler in previous.items():
            signal.signal(sig, handler)
        elapsed = time.monotonic() - started
        if credit and credit.epoch is not None and credit.epoch.exists():
            try:
                elapsed = credit.close()
            except OSError as close_error:
                # The unclosed epoch keeps its conservative prepaid charge.
                print("model-process: cannot close runtime ledger: " + str(close_error), file=sys.stderr)
        print("model-process: the checker did not start: " + str(error), file=sys.stderr)
        result = {"code": code, "reason": reason, "elapsed": elapsed}
        if reason == "timeout":
            result.update(measured=credit.measured + elapsed, charged=credit.charged + elapsed)
            atomic(directory / "done.json", result)
        atomic(options.result, result)
        return code
    reason = "completed"
    try:
        while child.poll() is None:
            now = time.monotonic()
            if interrupted.is_set():
                reason = "interrupted"
            elif credit and now >= credit.deadline():
                with credit.lock:
                    credit.expired = True
                    reason = "timeout" if credit.ack == credit.remaining else "ledger"
            elif remaining > 0 and now >= started + remaining:
                reason = "timeout"
            elif job_end and time.time() >= job_end - 60 - 2 * longest[0]:
                reason = "continues"
            else:
                time.sleep(0.02)
                continue
            stopping.set()
            kill()
            break
        stopping.set()
        code = child.wait()
        if reason != "completed":
            code = 124 if reason == "timeout" else 125
        # Kill descendants even if the launcher exits before its JVM.
        kill()
        finished.wait(5)
        stderr_finished.wait(5)
        if not finished.is_set() or not stderr_finished.is_set():
            # A stop during a long checkpoint copy keeps its cause. checkpoint.json still names the
            # last complete generation; the unfinished copy can never become it.
            if reason == "completed" or not copying.locked():
                reason, code = "incomplete_output", 125
        elapsed = time.monotonic() - started
        if credit:
            try:
                elapsed = credit.close()
            except OSError as error:
                print("model-process: cannot close runtime ledger: " + str(error), file=sys.stderr)
                reason, code = "ledger", 125
        result = {"code": code, "reason": reason, "elapsed": elapsed}
        if credit:
            result.update(measured=credit.measured + elapsed, charged=credit.charged + elapsed)
        if directory and reason not in ("continues", "interrupted", "ledger", "incomplete_output"):
            (directory / "files").mkdir(parents=True, exist_ok=True)
            for name in options.save:
                if Path(name).is_file():
                    shutil.copyfile(name, directory / "files" / Path(name).name)
            shutil.copyfile(stdout_path, directory / "stdout")
            shutil.copyfile(stderr_path, directory / "stderr")
            atomic(directory / "done.json", result)
            # Persist the result first. A checkpoint copy still in flight keeps its generations, and a
            # later replay removes them; this run never waits for it.
            if copying.acquire(blocking=False):
                try:
                    remove_generations(directory)
                finally:
                    copying.release()
        atomic(options.result, result)
        return code if code >= 0 else 128 - code
    finally:
        kill()
        if credit:
            credit.stopped.set()
        for sig, handler in previous.items():
            signal.signal(sig, handler)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--timeout", type=float, default=0)
    parser.add_argument("--result", required=True)
    parser.add_argument("--save", action="append", default=[])
    parser.add_argument("--tlc-meta")
    parser.add_argument("--tlc-main")
    parser.add_argument("command", nargs=argparse.REMAINDER)
    options = parser.parse_args()
    try:
        return process(options)
    except (ValueError, OSError, KeyError, json.JSONDecodeError) as error:
        print("model-process: " + str(error), file=sys.stderr)
        atomic(options.result, {"code": 125, "reason": "infrastructure", "elapsed": 0})
        return 125


if __name__ == "__main__":
    sys.exit(main())
