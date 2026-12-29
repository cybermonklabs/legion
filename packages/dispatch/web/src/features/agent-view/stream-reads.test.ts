import { afterEach, expect, spyOn, test } from "bun:test";
import { PICTURE_SHOWN_MAX_BYTES } from "@legion/contracts/dispatch-text-rules";

import { api } from "../../api/client";
import { readAgentStreamImage } from "./stream-reads";

const SESSION = "session-1";

const piece = (data: string, next?: string, session = SESSION) =>
  ({
    frames: [],
    image: { data, ...(next === undefined ? {} : { next }) },
    kind: "history",
    session_id: session,
    v: 1,
  }) as never;

let restore: (() => void) | undefined;

afterEach(() => {
  restore?.();
  restore = undefined;
});

function serve(pages: Record<string, unknown>) {
  restore?.();
  const read = spyOn(api, "getAgentStreamHistory").mockImplementation(
    async (_session, before) => pages[before] as never
  );
  restore = () => read.mockRestore();
  return read;
}

test("joins an image's pieces in the order their cursors name them", async () => {
  serve({ "pic-1": piece("QUJD", "pic-2"), "pic-2": piece("REVG") });
  const blob = await readAgentStreamImage(
    SESSION,
    "pic-1",
    "image/png",
    new AbortController().signal
  );
  expect(blob.type).toBe("image/png");
  expect(await blob.text()).toBe("ABCDEF");
});

test("refuses pieces that name a cursor twice", async () => {
  const read = serve({ "pic-1": piece("QUJD", "pic-2"), "pic-2": piece("REVG", "pic-1") });
  await expect(
    readAgentStreamImage(SESSION, "pic-1", "image/png", new AbortController().signal)
  ).rejects.toThrow("An image's pieces name a cursor twice");
  expect(read).toHaveBeenCalledTimes(2);
});

test("refuses an image that grows past the largest picture the view shows", async () => {
  const whole = "A".repeat(Math.ceil(PICTURE_SHOWN_MAX_BYTES / 3) * 4 + 4);
  serve({
    "pic-1": piece(whole.slice(0, 4_000_000), "pic-2"),
    "pic-2": piece(whole.slice(4_000_000)),
  });
  const read = readAgentStreamImage(SESSION, "pic-1", "image/png", new AbortController().signal);
  await expect(read).rejects.toThrow("An image past its shown size");
});

test("refuses a piece of another session or a page that is not a piece", async () => {
  serve({ "pic-1": piece("QUJD", undefined, "session-2") });
  await expect(
    readAgentStreamImage(SESSION, "pic-1", "image/png", new AbortController().signal)
  ).rejects.toThrow("Invalid agent image piece");
  serve({ "pic-1": { frames: [], kind: "history", session_id: SESSION, v: 1 } });
  await expect(
    readAgentStreamImage(SESSION, "pic-1", "image/png", new AbortController().signal)
  ).rejects.toThrow("Invalid agent image piece");
});
