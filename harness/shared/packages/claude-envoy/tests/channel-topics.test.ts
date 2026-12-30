import { expect, test } from "bun:test"
import { connect } from "@nats-io/transport-node"
import { type ChannelTopics, createChannelTopics, deliveryIdentity } from "../src/channel-topics"
import { FakeNatsServer } from "./fake-nats-server"

const THREAD = "notifications.github.acme-org.example-repo.issue.3.>"
const COMMENT = "notifications.github.acme-org.example-repo.issue.3.comment"

test("keeps each valid dedupe identity when a sibling identity field is empty", () => {
  const identityOf = (identity: Record<string, string>) => {
    const parsed = deliveryIdentity(
      JSON.stringify({ source: "github", topic: COMMENT, issued_at: 1, ...identity }),
    )
    return { event_id: parsed?.event_id, dedupe_key: parsed?.dedupe_key }
  }

  expect(identityOf({ event_id: "evt-valid-event", dedupe_key: "" })).toEqual({
    event_id: "evt-valid-event",
    dedupe_key: undefined,
  })
  expect(
    identityOf({ event_id: "", dedupe_key: "dispatch.valid-key", source: "dispatch" }),
  ).toEqual({ event_id: undefined, dedupe_key: "dispatch.valid-key" })
  expect(identityOf({ event_id: "" })).toEqual({ event_id: undefined, dedupe_key: undefined })
  expect(identityOf({ event_id: "", dedupe_key: "", source: "dispatch" })).toEqual({
    event_id: undefined,
    dedupe_key: undefined,
  })
  expect(identityOf({})).toEqual({ event_id: undefined, dedupe_key: undefined })
  expect(deliveryIdentity("not an Envoy envelope")).toBeUndefined()
})

test("subscribes nothing for a followed topic, and closes the connection at shutdown", async () => {
  let stopBroker: (() => Promise<void>) | undefined
  let followed: ChannelTopics | undefined
  try {
    const broker = new FakeNatsServer()
    stopBroker = () => broker.stop()
    const connection = await connect({ servers: broker.url })
    followed = createChannelTopics(() => connection)

    followed.follow(THREAD)
    expect(followed.topics()).toEqual([
      "notifications.github.acme-org.example-repo.issue.3",
      THREAD,
    ])
    expect(broker.subscribed).toEqual([])

    await followed.close()
    expect(followed.topics()).toEqual([])
    expect(connection.isClosed()).toBe(true)
  } finally {
    await followed?.close()
    await stopBroker?.()
  }
})

test("unfollow drops a topic from topics() at once", async () => {
  let stopBroker: (() => Promise<void>) | undefined
  let followed: ChannelTopics | undefined
  try {
    const broker = new FakeNatsServer()
    stopBroker = () => broker.stop()
    const connection = await connect({ servers: broker.url })
    followed = createChannelTopics(() => connection)

    followed.follow(COMMENT)
    followed.unfollow([COMMENT])
    expect(followed.topics()).toEqual([])
  } finally {
    await followed?.close()
    await stopBroker?.()
  }
})
