import { beforeAll, expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { decode } from "@toon-format/toon";
import { type BaseReleaseReader, loadBaseReleaseReader } from "../../test/base-release-reader";

type DirectPostFrame = {
  readonly event: {
    readonly id: number;
    readonly issue_key: string | null;
    readonly type: string;
    readonly actor: { readonly kind: string; readonly id: string };
    readonly created_at: string;
    readonly payload: { readonly id: string; readonly body: string };
  };
  readonly delivery: {
    readonly attempt: number;
    readonly comment_id: string;
    readonly mode: "aside" | "btw" | "steer";
    readonly target: string;
  };
};

const frames = JSON.parse(
  readFileSync(
    new URL(
      "../../../envoy/cmd/listener/testdata/release_one_direct_post_frames.json",
      import.meta.url
    ),
    "utf8"
  )
) as readonly {
  readonly kind: string;
  readonly frame: DirectPostFrame;
  readonly withheld?: boolean;
}[];
const directory = temporaryDirectory("base-release-reader");
let base: BaseReleaseReader;

beforeAll(async () => {
  base = await loadBaseReleaseReader(directory);
});

function envelope(frame: unknown): string {
  return JSON.stringify({
    event_id: "base-release-reader",
    source: "dispatch",
    source_event_id: "base-release-reader",
    topic: "notifications.agent.s-alpha",
    issued_at: 1,
    payload_summary: "Dispatch update",
    payload: JSON.stringify(frame),
  });
}

test("the archived base reader shows every release-one frame as a comment card", () => {
  expect(
    frames
      .filter(({ withheld }) => withheld !== true)
      .map(({ kind }) => kind)
      .sort()
  ).toEqual(
    [
      "direct post",
      "reply in a direct conversation",
      "broadcast copy",
      "Ask Rewrite side question",
      "Define side question",
      "carried direct post",
    ].sort()
  );
  for (const { kind, frame } of frames) {
    const rendered = base.renderInbound(envelope(frame), "s-alpha");
    expect(rendered.skip, kind).toBe(false);
    expect(rendered.malformedDelivery, kind).toBeUndefined();
    expect(rendered.rejectedDelivery, kind).toBeUndefined();
    expect(rendered.delivery, kind).toMatchObject({
      resource: "comment",
      id: frame.delivery.comment_id,
      attempt: frame.delivery.attempt,
      mode: frame.delivery.mode,
      body: frame.event.payload.body,
    });
    expect(decode(rendered.content), kind).toMatchObject({
      envoy: {
        dispatch: {
          type: "comment.created",
          actor: frame.event.actor,
          payload: { body: frame.event.payload.body },
        },
      },
    });
  }
});

test("the archived base reader refuses a comment frame with no delivery", () => {
  const first = frames[0];
  if (first === undefined) throw new Error("the release-one frame fixture has no frames");
  const malformed = { event: first.frame.event };
  expect(base.DispatchTargetedFrameSchema.safeParse(malformed).success).toBe(false);
  const rendered = base.renderInbound(envelope(malformed), "s-alpha");
  expect(rendered.delivery).toBeUndefined();
  expect(rendered.rejectedDelivery).toBeUndefined();
  expect(decode(rendered.content)).toMatchObject({ envoy: { unrecognised: "payload" } });
  expect(decode(rendered.content)).not.toHaveProperty("envoy.dispatch");
});
