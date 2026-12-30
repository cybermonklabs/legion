import { test, expect, afterEach } from 'bun:test'
import { writeFileSync, mkdirSync, appendFileSync, mkdtempSync, readdirSync, rmSync } from 'node:fs'
import { createCodexHostRecords } from './packages/claude-envoy/src/codex/codex-host-records'
import { hostFileSteps } from './packages/claude-envoy/src/host-file-records'
import { codexInboxDirectory, putInbox, takeInbox, HOOK_CONTEXT_MAX_BYTES, inboxContext } from './packages/claude-envoy/src/codex/codex-inbox'
import { mayHoldTaken } from './packages/claude-envoy/src/taken-lines'
import { codexTakes } from './packages/claude-envoy/src/codex/codex-takes'

const home = mkdtempSync(import.meta.dir+'/rows-')
const thread = '01a2b5d3-56bd-7681-b489-339810d0ce49'
const binding = { sessionId: thread, journalId: thread }
const path = home + '/sessions/rollout-2026-12-27T05-01-00-' + thread + '.jsonl'
mkdirSync(home+'/sessions')
writeFileSync(path,JSON.stringify({ordinal:0,type:'session_meta',payload:{session_id:thread,id:thread}})+'\n')
const store = createCodexHostRecords({binding,codexHome:home,stateDirectory:home,steps:hostFileSteps()})
afterEach(async()=>{await store.close()})
const now = Date.now()
const items = ['first','second'].map(id => ({content:id+' message',dispatchMessageId:id,dispatchAttempt:1,identity:{sessionId:thread,source:'dispatch',person:{resource:'message',id,target:`session:${thread}`,mode:'steer',attempt:1}}}))
const acceptances = items.map(({identity})=>({format:1,required:true,...binding,id:crypto.randomUUID(),recordedAt:now,kind:'acceptance-attempt',payload:{identity,acceptedAt:now}}))
function appendMessage(text:string, at:number, clientId?:string) {
  const timestamp = new Date(at).toISOString()
  const role = clientId ? 'user' : 'developer'
  const metadata = {content_item_kinds:[clientId?'user.text':'hooks.additional_context']}
  const row = {timestamp,ordinal:1,type:'response_item',payload:{type:'message',id:'msg_'+crypto.randomUUID(),role,content:[{type:'input_text',text}],internal_chat_message_metadata_passthrough:metadata}}
  appendFileSync(path,JSON.stringify(row)+'\n')
  if(clientId) appendFileSync(path,JSON.stringify({timestamp,ordinal:2,type:'event_msg',payload:{type:'item_completed',item:{type:'UserMessage',id:crypto.randomUUID(),client_id:clientId,content:[{type:'text',text}]}}})+'\n')
}

test('two posts saved in one hook with failed context index',async()=>{
  expect((await store.append(binding,acceptances)).kind).toBe('committed')
  const directory = codexInboxDirectory(home,thread)
  const names = []
  for(const item of items) names.push(await putInbox(directory,item))
  writeFileSync(directory+'/contexts','cannot make directory here')
  await expect(takeInbox(directory,'hook',HOOK_CONTEXT_MAX_BYTES)).rejects.toThrow()
  expect(readdirSync(directory+'/waiting').sort()).toEqual([...names].sort())
  rmSync(directory+'/contexts')
  const taken = await takeInbox(directory,'hook',HOOK_CONTEXT_MAX_BYTES)
  expect(taken.map(({name})=>name)).toEqual(names)
  appendMessage(inboxContext(taken.map(x=>x.item)),now+500)
  const matched = []
  for (const {identity} of items) matched.push((await store.findRow(binding,identity)).kind)
  expect(matched).toEqual(['found','found'])
})

test('unrelated terminal negation with old marker',async()=>{
  appendMessage('Do not deploy yet',now-8000,crypto.randomUUID())
  const rows = await store.takenLines()
  if(rows.kind!=='found') throw Error(JSON.stringify(rows))
  console.log(rows.value)
  const seen = await mayHoldTaken(rows.value,{takenAt:now,until:now+1000},'deploy',async()=>'deploy')
  expect(seen).toBe(false)
})

test('second held save delays queue submission past timestamp window',async()=>{
  expect((await store.append(binding,acceptances)).kind).toBe('committed')
  const command = {executable:home+'/codex',codexHome:home,env:{TMPDIR:process.env.TMPDIR}}
  writeFileSync(command.executable,`#!/bin/sh\nexit 0\n`,{mode:0o700})
  const wall = Date.now.bind(Date)
  const delayed = {...store,recordHeld:async(...args)=>{Date.now=()=>wall()+31000; return store.recordHeld(...args)}}
  const takes = codexTakes(home,console.error,{sessionOf:()=>thread,of:()=>delayed,hold:()=>undefined,process:()=>({pid:process.pid}),signal:AbortSignal.timeout(6000)})
  try {
    await takes.queue(command,thread,items[0])
    const at=Date.now()
    appendMessage(items[0].content,at,Bun.randomUUIDv7('hex',at))
    const found = await store.findRow(binding,items[0].identity)
    expect(found.kind).toBe('found')
  } finally { Date.now=wall }
})

test('complete malformed second row of older thread',async()=>{
  const pod = { sessionId:'pod-session',journalId:'pod-session' }
  const config = {binding:pod,codexHome:home,stateDirectory:home,steps:hostFileSteps()}
  const old = createCodexHostRecords({...config,thread})
  expect((await old.nameThread()).kind).toBe('found')
  await old.close()
  appendFileSync(path,'{broken row}\n')
  const next = createCodexHostRecords({...config,thread:'01a2b5eb-c405-7902-98a7-2a8fe916f19d'})
  try {
    const named = await next.nameThread()
    console.log(named)
    expect(named.kind).toBe('found')
    expect((await next.listLegacyRows()).kind).toBe('unavailable')
  } finally {await next.close()}
})
