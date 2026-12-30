import {expect,test} from 'bun:test'
import {Database} from 'bun:sqlite'
import {mkdirSync, writeFileSync, utimesSync} from 'node:fs'
import {join} from 'node:path'
import {createCodexHostRecords} from './packages/claude-envoy/src/codex/codex-host-records'
import {takeOverCodexRecords} from './packages/claude-envoy/src/codex/codex-record-takeover'
import {hostFileSteps} from './packages/claude-envoy/src/host-file-records'
import {inboxContext} from './packages/claude-envoy/src/codex/codex-inbox'
import {isKeptHandoffOf} from './packages/claude-envoy/src/codex/codex-delivery'
import {codexPhaseNewsDirectory,prepareManagedCodexHandoff,readManagedCodexHandoffsOf} from './packages/claude-envoy/src/legion/codex-phase-news'
import {recordTakenMessage,takenMessagesDirectory,takenMarkerName} from './packages/claude-envoy/src/taken-messages'
import {userTurnStateFile} from './packages/claude-envoy/src/user-turn-state'
import {personIdentity} from './packages/claude-envoy/src/claude-record-takeover'
import {decideDelivery} from '@legion/envoy-client/host/identity'

test('old managed handoff must not take new retry', async () => {
  const messageId = '019c0000-0000-7000-8000-000000000001'
  const sessionId = '01a2b5d3-56bd-7681-b489-339810d0ce49'
  const binding = {sessionId, journalId: sessionId}
  const prior = new Date(Date.now()-73*3600000)
  const root=join(import.meta.dir,crypto.randomUUID())
  const dir=join(root,'sessions','2026','12','27');mkdirSync(dir,{recursive:true})
  const source={home:root,sessionID:sessionId,claimToken:'claim',generation:1,retryLockedUntil:new AbortController().signal}
  const original={content:'Please do it.',dispatchMessageId:messageId,dispatchAttempt:1,eventId:'evt-1'}
  const inbox=join(root,'codex-inbox',sessionId)
  await prepareManagedCodexHandoff(source,inbox,'1.json',original)
  const db=new Database(join(codexPhaseNewsDirectory(root,sessionId),'phase-inputs.sqlite'))
  db.run('ALTER TABLE managed_handoff DROP COLUMN attempt')
  db.run('UPDATE phase_input SET host_confirmed=1,settled=1')
  db.close()
  const text=inboxContext([original])
  const path=join(dir,`rollout-2026-12-27T05-01-00-${sessionId}.jsonl`)
  const rows=[{type:'session_meta',payload:{id:sessionId,session_id:sessionId,history_mode:'paginated'}},{type:'response_item',payload:{type:'message',role:'developer',id:'msg_a',content:[{type:'input_text',text}],internal_chat_message_metadata_passthrough:{content_item_kinds:['hooks.additional_context']}}}]
  writeFileSync(path,rows.map((entry,ordinal)=>JSON.stringify({timestamp:prior.toISOString(),ordinal,...entry})+'\n').join(''))
  await recordTakenMessage(root,{sessionId,messageId})
  utimesSync(join(takenMessagesDirectory(root,sessionId),takenMarkerName(messageId)), prior,prior)
  writeFileSync(userTurnStateFile(root, sessionId),JSON.stringify({handled:[`${messageId}#1`],commands:[],rows:[]}))
  const records=createCodexHostRecords({binding,codexHome:root,stateDirectory:root,steps:hostFileSteps(),transcriptPath:()=>path})
  try {
    const opened=await takeOverCodexRecords({binding,records,stateDirectory:root,listenerTopics:async()=>[]})
    if(opened.kind!=='found') throw Error(JSON.stringify(opened))
    const retry={...personIdentity(binding,messageId,2,'steer'),eventId:'evt-2'}
    expect(decideDelivery(opened.value,retry,undefined,Date.now()).kind).toBe('unseen')
    const now=Date.now()
    const appended=await records.append(binding,[{kind:'acceptance-attempt',format:1,required:true,...binding,id:crypto.randomUUID(),recordedAt:now,payload:{identity:retry,acceptedAt:now}}])
    expect(appended.kind).toBe('committed')
    const [handoff]=await readManagedCodexHandoffsOf(source,{messageId,eventId:retry.eventId})
    expect(handoff.attempt).toBeNull()
    const attempt=handoff.attempt??undefined
    const identity=await records.acceptedIdentity(handoff.messageId,handoff.eventId??undefined,attempt)
    const kept={content:handoff.content,dispatchMessageId:handoff.messageId,dispatchAttempt:attempt,eventId:handoff.eventId,identity}
    console.log({keptEvent:kept.eventId,stage:handoff.admission==='prepared'&&handoff.hostConfirmed===0,confirmed:handoff.hostConfirmed,attributedEvent:identity?.eventId,retryRow:await records.findRow(binding,retry)})
    expect(isKeptHandoffOf(kept,retry)).toBe(false)
  } finally {await records.close()}
})
