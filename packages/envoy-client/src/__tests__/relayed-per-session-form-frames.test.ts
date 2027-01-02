import { describe, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { decode } from "@toon-format/toon";
import { renderInbound } from "../delivery";

interface RecordedFrame {
  readonly headers: Readonly<Record<string, string>>;
  readonly data: string;
}

const fixture = JSON.parse(
  readFileSync(
    new URL("../../../contracts/fixtures/relayed-per-session-form-frames.json", import.meta.url),
    "utf8"
  )
) as { readonly session: string; readonly frames: readonly RecordedFrame[] };

interface Card {
  readonly envoy: {
    readonly to?: unknown;
    readonly from?: unknown;
    readonly summary?: unknown;
    readonly message?: unknown;
    readonly dispatch?: unknown;
    readonly unrecognised?: unknown;
  };
}

function member(value: unknown, name: string): unknown {
  return typeof value === "object" && value !== null ? Reflect.get(value, name) : undefined;
}

describe("the frames of a session's per-session forms", () => {
  const own = `notifications.agent.${fixture.session}`;

  test("the fixture holds a frame of Dispatch, of GitHub and of Envoy", () => {
    const sources = fixture.frames.map((frame) => member(JSON.parse(frame.data), "source"));
    expect([...new Set(sources)].sort()).toEqual(["dispatch", "envoy", "github"]);
  });

  for (const recorded of fixture.frames) {
    const envelope: unknown = JSON.parse(recorded.data);
    const source = member(envelope, "source");
    test(`renders ${String(source)}'s ${String(member(envelope, "event_id"))} as a card to the session`, () => {
      const rendered = renderInbound(recorded.data, fixture.session, own);
      expect(rendered.skip).toBe(false);
      const card = decode(rendered.content) as unknown as Card;
      expect(card.envoy.to).toBe(`you (${fixture.session})`);
      expect(card.envoy.from).toBe(source);
      expect(card.envoy.unrecognised).toBeUndefined();
      if (source === "dispatch") {
        expect(card.envoy.dispatch).toBeDefined();
      } else if (source === "github") {
        expect(member(card.envoy.message, "repo")).toBe("acme/pub");
      } else {
        expect(card.envoy.summary).toBeDefined();
      }
    });
  }
});
