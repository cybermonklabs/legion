import { StringCodec } from "nats"
import { dialChannelNats } from "../src/channel-connection"

const { NATS_TEST_URL: url, NATS_TEST_SEED: seed } = process.env
if (url === undefined || seed === undefined) throw new Error("NATS test settings are missing")
const opened = await dialChannelNats(
  {
    natsUrls: [url],
    natsServersSetting: "NATS_TEST_URL",
    natsCredential: { kind: "seed", seed: { value: seed, source: "test" } },
  },
  "claude-wss-test",
  (message) => console.error(message),
  undefined,
  AbortSignal.timeout(10_000),
)
try {
  const subject = `claude.test.${crypto.randomUUID().replaceAll("-", "")}`
  const subscription = opened.connection.subscribe(subject)
  await opened.connection.flush()
  opened.connection.publish(subject, StringCodec().encode("delivered"))
  const { promise: expired, reject } = Promise.withResolvers<never>()
  const timer = setTimeout(() => reject(new Error("Claude NATS message was not delivered")), 5_000)
  try {
    const received = await Promise.race([subscription[Symbol.asyncIterator]().next(), expired])
    if (received.done || StringCodec().decode(received.value.data) !== "delivered") {
      throw new Error("Claude NATS message was wrong")
    }
  } finally {
    clearTimeout(timer)
    subscription.unsubscribe()
  }
  console.log("delivered")
} finally {
  opened.stop()
  await opened.connection.close()
}
