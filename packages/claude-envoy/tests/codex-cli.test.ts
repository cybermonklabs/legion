import { expect, setDefaultTimeout, test } from "bun:test"
import { chmodSync, readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { askSideQuestion, listNativeHooks, readNativeConfigLayers } from "../src/codex/codex-cli"
import { waitFor } from "./channel-session-harness"

const scratch = temporaryDirectories("codex-rpc")
setDefaultTimeout(HANG_GUARD_MS)

function server(mode = "answer") {
  const root = scratch()
  const executable = join(root, "codex")
  const calls = join(root, "calls.jsonl")
  const pid = join(root, "pid")
  writeFileSync(
    executable,
    `#!${process.execPath}
import {appendFileSync,writeFileSync} from "node:fs";
import {createInterface} from "node:readline";
writeFileSync(${JSON.stringify(pid)}, String(process.pid));
const mode = ${JSON.stringify(mode)};
const send = value => process.stdout.write(JSON.stringify(value)+"\\n");
for await (const line of createInterface({input:process.stdin})) {
  const call = JSON.parse(line);
  appendFileSync(${JSON.stringify(calls)}, JSON.stringify(call)+"\\n");
  if (call.method === "initialized") continue;
  if (mode === "exit") { process.stderr.write("x".repeat(10000)+"native diagnostic"); process.exit(7); }
  if (mode === "epipe") { process.stdin.destroy(); process.exit(8); }
  if (mode === "timeout") continue;
  if (call.method === "initialize") {
    process.stdout.write("not JSON\\nnull\\n");
    send({id:1000,result:{ignored:true}});
    send({id:call.id,result:{}});
    continue;
  }
  if (mode === "rpc-error") { send({id:call.id,error:{message:"native refusal"}}); continue; }
  if (call.method === "hooks/list") {
    send({id:call.id,result:{data:[{hooks:[]}]}});
  } else if (call.method === "config/read") {
    send({id:call.id,result:{layers:[{name:{type:"user"},config:{features:{hooks:true}}}]}});
  } else if (call.method === "thread/fork") {
    send({id:call.id,result:{thread:{id:"fork"}}});
  } else if (call.method === "turn/start") {
    send({id:call.id,result:{turn:{id:"turn"}}});
    if (mode === "failed-turn") {
      send({method:"turn/completed",params:{threadId:"fork",turn:{id:"turn",status:"failed",error:{message:"turn refused"}}}});
    } else if (mode === "tool-request") {
      send({id:99,method:"item/commandExecution/requestApproval",params:{threadId:"fork"}});
    } else {
      // Split inside a UTF-8 code point, not just between JSON lines.
      const bytes=Buffer.from(JSON.stringify({method:"item/completed",params:{threadId:"fork",item:{type:"agentMessage",text:"José"}}})+"\\n");
      const cut=bytes.indexOf(Buffer.from("é"))+1;
      process.stdout.write(bytes.subarray(0,cut));
      const flushed = Promise.withResolvers(); setImmediate(flushed.resolve); await flushed.promise;
      process.stdout.write(bytes.subarray(cut));
      send({method:"turn/completed",params:{threadId:"other",turn:{status:"failed"}}});
      send({method:"turn/completed",params:{threadId:"fork",turn:{id:"turn",status:"completed"}}});
    }
  } else if (call.id === 99) {
    if (call.error?.code !== -32601) throw new Error("tool approval was not refused");
    send({method:"turn/completed",params:{threadId:"fork",turn:{id:"turn",status:"failed",error:{message:"tool refused"}}}});
  }
}
`,
  )
  chmodSync(executable, 0o755)
  return { command: { executable, codexHome: root, env: {} }, calls, pid }
}

async function stopped(pidFile: string) {
  const pid = Number(readFileSync(pidFile, "utf8"))
  await waitFor(async () => {
    try {
      process.kill(pid, 0)
      return false
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ESRCH") throw error
      return true
    }
  }, "the disposable Codex app-server to exit")
}

test("Codex configuration and side questions share initialized RPC framing and clean up each child", async () => {
  for (const operation of ["hooks", "config", "question"]) {
    const rig = server()
    if (operation === "hooks") expect(await listNativeHooks(rig.command, "/work")).toEqual([])
    else if (operation === "config")
      expect(await readNativeConfigLayers(rig.command, "/work", [])).toEqual([
        { name: { type: "user" }, config: { features: { hooks: true } } },
      ])
    else expect(await askSideQuestion(rig.command, "original", "question")).toBe("José")
    await stopped(rig.pid)
    const calls = readFileSync(rig.calls, "utf8")
      .trim()
      .split("\n")
      .map((line) => JSON.parse(line))
    expect(calls.filter((call) => call.method === "initialize")).toHaveLength(1)
    expect(calls[1]?.method).toBe("initialized")
    if (operation === "question") {
      expect(calls.find((call) => call.method === "thread/fork")?.params).toEqual({
        approvalPolicy: "never",
        ephemeral: true,
        excludeTurns: true,
        sandbox: "read-only",
        threadId: "original",
      })
    }
  }
})

for (const mode of ["rpc-error", "exit", "epipe", "timeout", "failed-turn", "tool-request"]) {
  test(`Codex RPC ${mode} refuses and leaves no app-server child`, async () => {
    const rig = server(mode)
    const question = mode === "failed-turn" || mode === "tool-request"
    // This row exercises the real process deadline; fake time cannot advance the child process.
    const call = question
      ? askSideQuestion(rig.command, "original", "question", 5000)
      : listNativeHooks(rig.command, "/work", [], mode === "timeout" ? 1000 : 5000)
    const reason =
      mode === "rpc-error"
        ? "native refusal"
        : mode === "failed-turn"
          ? "turn refused"
          : mode === "tool-request"
            ? "tool refused"
            : mode === "timeout"
              ? "did not answer within"
              : "app-server"
    await expect(call).rejects.toThrow(reason)
    if (mode === "exit") {
      const error: unknown = await call.catch((error) => error)
      expect(error).toBeInstanceOf(Error)
      expect((error as Error).message).toContain("native diagnostic")
      expect((error as Error).message.length).toBeLessThan(2500)
    }
    await stopped(rig.pid)
  })
}
