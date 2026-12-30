import { test, expect } from 'bun:test'
import { mkdirSync, writeFileSync } from 'node:fs'
import { codexTakes } from './packages/claude-envoy/src/codex/codex-takes'
import { createCodexDelivery } from './packages/claude-envoy/src/codex/codex-delivery'
import { createCodexHostRecords } from './packages/claude-envoy/src/codex/codex-host-records'
import { hostFileSteps } from './packages/claude-envoy/src/host-file-records'
import { digestOfWords } from '@legion/envoy-client/host/identity'
import { queueAppServer } from './packages/claude-envoy/tests/codex-queue-standin'

test('earlier unqueued card A after recovery reaches queue before card B', async () => {
  const home = import.meta.dir + '/after-restart'
  const thread = '01a2b5d3-56bd-7681-b489-339810d0ce49'
  const binding = { sessionId: thread, journalId: thread }
  const command = {executable: home+'/codex',codexHome:home,env:{TMPDIR:process.env.TMPDIR}}
  mkdirSync(home+'/sessions',{recursive:true})
  mkdirSync(home+'/calls')
  writeFileSync(command.executable,`#!/bin/sh\n${queueAppServer(home+'/calls')}\nexit 1\n`,{mode:0o700})
  const path = home + '/sessions/rollout-2026-12-27T05-01-00-' + thread + '.jsonl'
  writeFileSync(path,JSON.stringify({ordinal:0,type:'session_meta',payload:{session_id:thread,id:thread}})+'\n')
  const store = createCodexHostRecords({binding,codexHome:home,stateDirectory:home,steps:hostFileSteps(),now:()=>Date.now()-60000})
  const record = { pid: process.pid }
  const takes = codexTakes(home,console.error,{ sessionOf:()=>thread,of:()=>store,hold:()=>undefined,process:()=>record,signal:AbortSignal.timeout(9000) })
  const given: string[] = []
  const adapter = createCodexDelivery({sessionId:()=>thread,inboxDirectory:()=>home+'/inbox',isWithCodex:(name,item,waits)=>takes.isWithCodex(command,name,item,waits),queue:async (item)=>{given.push(item.eventId)},warn:console.error})
  const [a,b] = ['A','B'].map(eventId=>({eventId,content:`envoy:\n  id: ${eventId}\n  from: ses_peer\n  message: ${eventId}`,cardIdentity:{sessionId:thread,source:'agent',sessionMail:true,eventId,sender:'ses_peer',wordsDigest:digestOfWords(JSON.stringify([null,eventId]))}}))
  try {
    const saved = await store.recordHeld(a.cardIdentity,a.content,thread,record)
    expect(saved.kind).toBe('found')
    await Promise.all([adapter.deliver(a),adapter.deliver(b)])
    expect(given).toEqual(['A','B'])
  } finally { await adapter.stop(); await store.close() }
},11000)
