import { expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { envoyNoticeText, type FailureNotice, failureNoticeFields } from "../delivery-ledger";

// The daemon's Claude Code bridge reads a relay's notice of a frame it gave up by its words
// (noticeHeader, noticeEvent, noticeSend and toonString in
// packages/daemon/internal/claudebridge/inbox.go), and its TestFailureNoticesReadTheContractsFixture
// reads each notice this test writes to the fixture: a change of the notice's first fields here
// that the bridge does not follow is red there. `UPDATE_FIXTURES=1` writes the fixture again.

const FIXTURE = new URL("../../../contracts/fixtures/envoy-failure-notices.json", import.meta.url);

type Notice = Omit<FailureNotice, "envelope">;

interface Fixture {
  readonly description: string;
  readonly cases: readonly {
    readonly name: string;
    readonly notice: Notice;
    readonly text: string;
  }[];
}

const fixture = JSON.parse(readFileSync(FIXTURE, "utf8")) as Fixture;

const base = {
  sender: "session:agent-a",
  summary: "the agent's summary",
  publishedAt: "2026-12-18T10:00:00Z",
  error: "the session's host refused the frame",
  readWith: "dispatch read",
} as const;

/** Each notice the fixture holds: of an agent's message, which names no Send, of a person's Send,
 *  and of a Send whose event id, message id and summary TOON quotes. */
const notices: readonly { readonly name: string; readonly notice: Notice }[] = [
  {
    name: "a notice of an agent's message",
    notice: { ...base, eventId: "evt-agent-1", readWith: "envoy_inbox" },
  },
  {
    name: "a notice of a person's Send",
    notice: {
      ...base,
      eventId: "evt-send",
      send: { messageId: "0f8e3a52-6c1d-4b7e-9a2f-3d4c5b6a7e81", attempt: 2 },
    },
  },
  {
    name: "a notice of a Send whose ids TOON quotes",
    notice: {
      ...base,
      eventId: "12345",
      summary: "two\nlines",
      send: { messageId: "67890", attempt: 3 },
    },
  },
];

test("each notice of the fixture is what envoyNoticeText writes of its fields", () => {
  const cases = notices.map(({ name, notice }) => ({
    name,
    notice,
    // failureNoticeFields reads no member of the envelope.
    text: envoyNoticeText(
      failureNoticeFields({ ...notice, envelope: {} as FailureNotice["envelope"] })
    ),
  }));
  if (process.env.UPDATE_FIXTURES === "1") {
    writeFileSync(FIXTURE, `${JSON.stringify({ ...fixture, cases }, null, 2)}\n`);
  }
  expect(cases).toEqual(fixture.cases as typeof cases);
});
