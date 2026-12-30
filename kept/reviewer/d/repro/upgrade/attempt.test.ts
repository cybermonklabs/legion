import {expect,test} from 'bun:test'
import {mkdirSync, writeFileSync, utimesSync} from 'node:fs'
import {join} from 'node:path'
import {createCodexHostRecords} from './packages/claude-envoy/src/codex/codex-host-records'
import {takeOverCodexRecords} from './packages/claude-envoy/src/codex/codex-record-takeover'
import {hostFileSteps} from './packages/claude-envoy/src/host-file-records'
import {inboxContext} from './packages/claude-envoy/src/codex/codex-inbox'
import {recordTakenMessage,takenMessagesDirectory,takenMarkerName} from './packages/claude-envoy/src/taken-messages'
import {userTurnStateFile} from './packages/claude-envoy/src/user-turn-state'
import {personIdentity} from './packages/claude-envoy/src/claude-record-takeover'
import {decideDelivery} from '@legion/envoy-client/host/identity'

test('attempt two was not shown', async () => {
  const id = '019c0000-0000-7000-8000-000000000001'
  const sessionId = '01a2b5d3-56bd-7681-b489-339810d0ce49'
  const binding = {sessionId, journalId: sessionId}
  const prior = new Date(Date.now()-73*3600000)
  const root=join(import.meta.dir,crypto.randomUUID())
  const dir=join(root,'sessions','2026','12','27');mkdirSync(dir,{recursive:true})
  const text=inboxContext([{content:'Please do it.',dispatchMessageId:id,dispatchAttempt:1}])
  const path=join(dir,`rollout-2026-12-27T05-01-00-${sessionId}.jsonl`)
  const rows=[{type:'session_meta',payload:{id:sessionId,session_id:sessionId,history_mode:'paginated'}},{type:'response_item',payload:{type:'message',role:'developer',id:'msg_a',content:[{type:'input_text',text}],internal_chat_message_metadata_passthrough:{content_item_kinds:['hooks.additional_context']}}}]
  writeFileSync(path,rows.map((entry,ordinal)=>JSON.stringify({timestamp:prior.toISOString(),ordinal,...entry})+'\n').join(''))
  await recordTakenMessage(root,{sessionId,messageId:id})
  utimesSync(join(takenMessagesDirectory(root,sessionId),takenMarkerName(id)), prior,prior)
  writeFileSync(userTurnStateFile(root, sessionId),JSON.stringify({handled:[`${id}#1`,`${id}#2`],commands:[],rows:[]}))
  const records=createCodexHostRecords({binding,codexHome:root,stateDirectory:root,steps:hostFileSteps(),transcriptPath:()=>path})
  try {
    const opened=await takeOverCodexRecords({binding,records,stateDirectory:root,listenerTopics:async()=>[]})
    if(opened.kind!=='found') throw Error(JSON.stringify(opened))
    const retry={...personIdentity(binding,id,2,'steer'),eventId:'attempt2'}
    const decision=decideDelivery(opened.value,retry,undefined,Date.now())
    console.log(JSON.stringify(decision))
    expect(decision.kind).toBe('unseen')
  } finally {await records.close()}
})
