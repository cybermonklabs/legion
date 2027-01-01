"""Test helper: answer the Bun checks' syntax-tree batches from one node process per compiler.

Run alone, each batch starts node and loads the TypeScript compiler, which costs about half a CPU second.
The source and action tests ask for about a hundred batches each, so their targets spent most of their
time loading the compiler and ran past the 60 s timeout on a busy CI runner. `serve_ast_answers()` sends
every batch of a test module, the tests' own and the ones the check asks for, to one long-lived server
instead.
"""
import contextlib
import json
import subprocess
from pathlib import Path
from unittest import addModuleCleanup, mock

CHECKER = Path(__file__).resolve().parent


class AstServers:
    """Call as `ast_answers(compiler, batch, ownership=False)`. A failed batch raises CalledProcessError,
    as the script run alone does."""

    def __init__(self, script):
        self.script = str(CHECKER / script)
        self.processes = {}

    def __call__(self, compiler, batch, ownership=False):
        key = str(Path(compiler).resolve())
        process = self.processes.get(key)
        if process is None:
            process = self.processes[key] = subprocess.Popen(
                ["node", str(CHECKER / "bun-ast-server.cjs"), key, self.script],
                stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True,
            )
        try:
            process.stdin.write(json.dumps([ownership, batch]) + "\n")
            process.stdin.flush()
            line = process.stdout.readline()
        except BrokenPipeError:
            line = ""
        if not line:
            del self.processes[key]
            with contextlib.suppress(BrokenPipeError):
                process.stdin.close()
            process.stdout.close()
            raise subprocess.CalledProcessError(process.wait(), process.args)
        reply = json.loads(line)
        if "error" in reply:
            raise subprocess.CalledProcessError(1, process.args, output=reply["error"])
        return reply["answer"]

    def close(self):
        for process in self.processes.values():
            with contextlib.suppress(BrokenPipeError):
                process.stdin.close()
            process.wait()
            process.stdout.close()
        self.processes.clear()


def serve_ast_answers(module, script):
    """Patch `<module>.ast_answers` with one server per compiler for `script` until the test module ends.
    Call it from setUpModule."""
    servers = AstServers(script)
    patcher = mock.patch(f"{module}.ast_answers", servers)
    patcher.start()
    addModuleCleanup(servers.close)
    addModuleCleanup(patcher.stop)
    return servers
