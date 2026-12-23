import { expect, spyOn, test } from "bun:test";
import { DISPATCH_TIMING_ID_HEADER } from "@legion/contracts/dispatch-api-limits";
import { spyOnTimingMarks } from "../__tests__/first-screen-timing";

import { nextFrame } from "../__tests__/frames";
import { createApiClient } from "../api/client";
import {
  beginNamedPress,
  identifyBrowserUser,
  registerNamedWrite,
  startBrowserVisit,
} from "./browser-timings";
import * as rum from "./rum";

// A press is timed to the first frame that shows its result. A live update can draw the saved
// comment before the POST's response arrives. That press still has a result and a request, so
// it still gives its mark.
test.each([
  ["issue", "", "main"],
  ["artifact", "/artifacts/notes-md", "desktop"],
  ["Spec", "/spec", "desktop"],
  ["phone Review", "/artifacts/notes-md", "review"],
  ["phone Thread", "/artifacts/notes-md", "thread"],
] as const)("marks the saved comment on the %s surface", async (_, suffix, place) => {
  const tracking = spyOn(rum, "rumTracking").mockReturnValue(true);
  const mark = spyOnTimingMarks();
  const reset = spyOn(rum, "setRumUser").mockReturnValue("changed");
  const startView = spyOn(rum, "startRumView").mockImplementation(() => {});
  const hidden = Object.getOwnPropertyDescriptor(document, "hidden");
  Object.defineProperty(document, "hidden", { configurable: true, value: false });
  const originalURL = location.href;
  const main = document.createElement("main");
  main.id = "main-content";
  document.body.append(main);
  const margin = document.createElement("aside");
  margin.dataset.marginSheet = "";
  margin.style.overflowY = "auto";
  margin.style.position = "fixed";
  const phone = place === "review" || place === "thread";
  margin.getBoundingClientRect = () =>
    phone ? new DOMRect(0, 200, 100, 100) : new DOMRect(0, 0, 100, 100);
  document.body.append(margin);
  const dialog = document.createElement("section");
  dialog.setAttribute("role", "dialog");
  dialog.style.position = "fixed";
  const thread = document.createElement("div");
  thread.style.overflowY = "auto";
  thread.getBoundingClientRect = () => new DOMRect(0, 50, 100, 100);
  dialog.append(thread);
  if (place === "thread") margin.append(dialog);
  const surface = place === "thread" ? thread : place === "main" ? main : margin;
  const shownTop = place === "thread" ? 75 : place === "review" ? 225 : 20;
  const send = document.createElement("button");
  surface.append(send);
  const issueKey = "EXAMPLE-1";
  const path = `/issues/${issueKey}${suffix}`;
  const timingId = "6b8adbc8-9422-4055-9250-4d858c646d17";
  const comment = (key: string, response: Promise<Response>) => {
    registerNamedWrite(
      key,
      beginNamedPress(
        "dispatch.issue.comment",
        { isTrusted: true, target: send, timeStamp: performance.now() - 1, type: "click" },
        issueKey
      )
    );
    return createApiClient(() => response).createComment(
      issueKey,
      { body: "Not telemetry" },
      { key }
    );
  };
  const saved = (id: string) =>
    Response.json({ id }, { headers: { [DISPATCH_TIMING_ID_HEADER]: timingId }, status: 201 });
  const draw = (id: string, top = shownTop) => {
    const row = document.createElement("div");
    row.dataset.issueCommentResult = id;
    row.textContent = "Result";
    row.getBoundingClientRect = () => new DOMRect(0, top, 20, 20);
    surface.append(row);
    return row;
  };
  const frames = async () => {
    for (const _ of [0, 1, 2, 3]) await nextFrame();
  };
  try {
    history.replaceState(null, "", path);
    startBrowserVisit(path, "/issues/:key/*", "issue", issueKey);

    // The answer comes first, then its own draw: the mark the press gives today.
    const first = "00000000-0000-4000-8000-0000000000c1";
    await comment("answer-first", Promise.resolve(saved(first)));
    draw("00000000-0000-4000-8000-0000000000c0");
    await frames();
    expect(mark).not.toHaveBeenCalled();
    if (phone) {
      // The right ID is still offscreen when clipped by its own scroller.
      const clipped = draw(first, 175);
      await frames();
      expect(mark).not.toHaveBeenCalled();
      clipped.remove();
    }
    draw(first);
    await frames();
    expect(mark).toHaveBeenCalledTimes(1);

    // A live update draws the saved comment, then the answer arrives.
    const second = "00000000-0000-4000-8000-0000000000c2";
    const answer = Promise.withResolvers<Response>();
    const pending = comment("live-first", answer.promise);
    await nextFrame();
    draw(second);
    await frames();
    answer.resolve(saved(second));
    await pending;
    await frames();
    expect(mark).toHaveBeenCalledTimes(2);
    expect(mark).toHaveBeenLastCalledWith(
      "dispatch.issue.comment",
      expect.objectContaining({
        request_id: timingId,
        request_route: "/api/v1/issues/{key}/comments",
      })
    );
  } finally {
    identifyBrowserUser(undefined);
    main.remove();
    margin.remove();
    history.replaceState(null, "", originalURL);
    if (hidden === undefined) Reflect.deleteProperty(document, "hidden");
    else Object.defineProperty(document, "hidden", hidden);
    startView.mockRestore();
    reset.mockRestore();
    mark.mockRestore();
    tracking.mockRestore();
  }
});
