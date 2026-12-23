import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { readDispatchPayload } from "@legion/contracts";
import { renderInbound } from "../delivery";
import { parseFrameJSON } from "../frame-json";

type PropertyFixture = { readonly passed: readonly string[]; readonly withheld: readonly string[] };

const fixture = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/dispatch-frame-property.json", import.meta.url),
    "utf8"
  )
) as PropertyFixture;

const session = "ses_v";
const own = `notifications.agent.${session}`;

function rawShownPayload(frame: string): unknown {
  const envelope = JSON.parse(frame) as { readonly payload?: unknown };
  if (typeof envelope.payload !== "string") return undefined;
  let value: unknown;
  try {
    value = parseFrameJSON(envelope.payload);
  } catch {
    return envelope.payload;
  }
  return readDispatchPayload(value).kind === "event" ? undefined : value;
}

function cardShowsPub(frame: string): boolean {
  let content: string;
  try {
    content = (renderInbound(frame, session, own) as { content: string }).content;
  } catch {
    return false;
  }
  const raw = rawShownPayload(frame);
  if (raw !== undefined) content += `\n${JSON.stringify(raw)}`;
  return /PUB/.test(content) || /pub-1/.test(content);
}

describe("the Dispatch frames the edge passes", () => {
  test("control: over the frames the edge withholds, the oracle finds cards that show PUB", () => {
    const showing = fixture.withheld.filter(cardShowsPub);
    console.log(
      `dispatch-frame property: of ${fixture.withheld.length} frames the edge withholds, ${showing.length} cards show PUB`
    );
    expect(showing.length).toBeGreaterThan(0);
  });

  test("control: the token's project beside another project's nested event shows PUB in the card", () => {
    const pubEvent = JSON.stringify({
      issue_key: "PUB-1",
      project: "PUB",
      type: "comment.created",
      actor: { kind: "user", id: "alice" },
      payload: { id: "c-1", body: "PUB's comment" },
    });
    const frame = JSON.stringify({
      source: "dispatch",
      event_id: "e-1",
      topic: own,
      payload: `{"event":${pubEvent},"project":"PRIV","issue_key":"PRIV-1"}`,
    });
    expect(cardShowsPub(frame)).toBe(true);
  });

  test("show another project's event in no card", () => {
    const showing = fixture.passed.filter(cardShowsPub);
    console.log(
      `dispatch-frame property: the edge passes ${fixture.passed.length} frames, ${showing.length} of whose cards show PUB`
    );
    expect(fixture.passed.length).toBeGreaterThan(0);
    expect(showing).toEqual([]);
  }, 120_000);
});
