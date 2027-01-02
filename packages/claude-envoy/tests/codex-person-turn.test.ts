import { expect, test } from "bun:test"
import { HostAbiDeliveryError } from "@legion/host-abi"
import { codexPersonTurnGate } from "../src/codex/codex-person-turn"

const delivery = { resource: "message", id: "post", attempt: 4, body: "text", issueKey: null, mode: "steer", replyFields: {} } as const
const rendered = { content: "rendered", skip: false, envelope: { source: "dispatch" }, dispatchActor: { kind: "user", id: "reader" }, delivery }
const accepted = { kind: "accepted", messageId: "post", attempt: 4, mode: "steer", body: "accepted body", conversation: "thread" } as const
const refused = { kind: "refused", messageId: "post", attempt: 4, reason: "stopped" } as const
const withdrawn = { kind: "withdrawn", messageId: "post", attempt: 4 } as const
const request = { key: crypto.randomUUID(), proof: "saved-proof" }

function trial(reply: unknown) {
  const saved: unknown[] = []
  let active = "thread"
  const send = async (session:string, id:string, data:unknown) => {
    saved.push({session,id,data})
    if (reply instanceof Error) throw reply
    return reply
  }
  const gate = codexPersonTurnGate({
    deliver: send,
    deliverPrepared: async (session:string, id:string, prepare:() => unknown) => {
      if (reply instanceof Error) throw reply
      return send(session,id,await prepare())
    },
  } as never, () => active)
  const input = { session:"thread", rendered, check() {}, prepare:async () => request }
  return { saved, input, run: () => gate(input as never), move: () => { active = "new" } }
}

test("the owner supplies the saved key only to the current subscriber", async () => {
  const r = trial({ id:"post", accepted:true, result:accepted })
  expect(await r.run()).toEqual(accepted)
  expect(r.saved).toMatchObject([{session:"thread",id:"post",data:{request,delivery,actor:{kind:"user",id:"reader"}}}])
})

test("a reply must match the event, the attempt and the acceptance flag for every outcome", async () => {
  for (const result of [accepted, refused, withdrawn]) {
    const valid = { id:"post",accepted:result.kind==="accepted",result }
    expect(await trial(valid).run()).toEqual(result)
    for (const bad of [{...valid,id:"wrong"},{...valid,result:undefined},{...valid,accepted:!valid.accepted},
      {...valid,result:{...result,messageId:"other"}},{...valid,result:{...result,attempt:3}},
      {...valid,result:{...result,attempt:undefined}}]) {
      await expect(trial(bad).run()).rejects.toThrow()
    }
  }
  for (const edit of [{ mode:"aside" },{ conversation:"another" },{ body:42 }]) {
    await expect(trial({id:"post",accepted:true,result:{...accepted,...edit}}).run()).rejects.toThrow()
  }
})

test("a session move or lost subscriber cannot select native handling", async () => {
  const moved = trial({ id:"post",accepted:true,result:accepted })
  moved.move()
  await expect(moved.run()).rejects.toThrow()
  expect(moved.saved).toHaveLength(0)
  for (const code of ["SUBSCRIBER_DISCONNECTED", "DUPLICATE_DELIVERY"] as const) {
    await expect(trial(new HostAbiDeliveryError("ambiguous",code)).run()).rejects.toThrow()
  }
  for (const code of ["STANDALONE", "NO_SUBSCRIBER"] as const) {
    const r=trial(new HostAbiDeliveryError("before reservation",code))
    expect(await r.run()).toBe("standalone")
    expect(r.saved).toHaveLength(0)
  }
})
