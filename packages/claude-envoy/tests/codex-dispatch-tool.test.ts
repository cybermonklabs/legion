import { expect, test } from "bun:test"
import { mkdtemp, rm } from "node:fs/promises"
import { join, resolve } from "node:path"
import { tmpdir } from "node:os"
import { until } from "@legion/test-fixtures/wait"

test("an existing Codex installation can call dispatch before its sibling is installed", async () => {
  const home = await mkdtemp(join(tmpdir(), "tool-owner-"))
  const entry = resolve(import.meta.dir,"../src/codex/codex-server.ts")
  const child = Bun.spawn([process.execPath,"--no-install","-e",`import {runCodexEnvoyServer} from ${JSON.stringify(entry)};await runCodexEnvoyServer()`], {
    cwd: resolve(import.meta.dir,".."), stdin:"pipe",stdout:"pipe",stderr:"pipe",
    env:{ HOME:home, TMPDIR:home, PATH:"/usr/local/bin:/usr/bin:/bin", PLUGIN_DATA:join(home,"envoy"), DISPATCH_URL:"http://127.0.0.1:1", ENVOY_URL:"http://127.0.0.1:1" },
  })
  const err=new Response(child.stderr).text()
  const reader=child.stdout.getReader()
  let buffer=""
  const read=(async()=>{ const decoder=new TextDecoder();for(;;){ const r=await reader.read(); if (r.done) return; buffer+=decoder.decode(r.value,{stream:true}) } })()
  const send=async(id:number,method:string,params:unknown)=>{
    child.stdin.write(JSON.stringify({id,method,jsonrpc:"2.0",params})+"\n")
    await child.stdin.flush()
    return until(`reply to ${method}`,()=>{
      if(child.exitCode!==null) throw new Error(`owner exited with ${child.exitCode}`)
      for (const row of buffer.split("\n").slice(0,-1)) {
        const answer=JSON.parse(row); if(answer.id===id) return answer.result
      }
      return undefined
    })
  }
  try {
    await send(1,"initialize",{protocolVersion:"2025-06-18",capabilities:{},clientInfo:{name:"test",version:"1"}})
    child.stdin.write(JSON.stringify({jsonrpc:"2.0",method:"notifications/initialized"})+"\n")
    const list=await send(2,"tools/list",{})
    const names=list.tools.map((t:{name:string})=>t.name)
    expect(names).toContain("envoy_send")
    expect(names.filter((name:string)=>name==="dispatch")).toEqual(["dispatch"])
    const result=await send(3,"tools/call",{name:"dispatch",arguments:{args:["--help"]}})
    expect(result.isError).toBe(true)
    expect(result.content[0].text).toContain("no Codex thread")
  } finally {
    child.stdin.end(); if(child.exitCode===null) child.kill("SIGTERM")
    await child.exited;await read
    const detail=await err
    await rm(home,{recursive:true,force:true})
    if (detail.includes("Cannot find")) throw new Error(detail.match(/Cannot find [^\n]+/)?.[0])
  }
})
