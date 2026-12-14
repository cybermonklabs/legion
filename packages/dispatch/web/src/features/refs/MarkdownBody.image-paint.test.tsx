import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { claimInboxOpenRenewal, InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";

beforeAll(warmMarkdownRenderer);
// Each case renders as it would for an Inbox open that is waiting for its paint.
let releaseRenewal: (() => void) | undefined;
beforeEach(() => {
  releaseRenewal = claimInboxOpenRenewal();
});
afterEach(() => releaseRenewal?.());

test("an image-only Inbox body renews the real text block when its image fails", async () => {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  const summary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  });
  // The summary leaves the picture's document out, so its link asks the names read whether a
  // delete marked it; nothing answers to the address, so it is gone.
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) => ({ gone: true, kind: "artifact", name: "", ref })),
  }));
  const view = renderWithQueries(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown="![shot.png](dispatch://CORE-1/artifact/shot-png@v1)" />
    </InboxOpenPaintScope>
  );
  try {
    const image = await view.findByRole("img", { name: "shot.png" });
    expect(image.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    const previous = view.container.querySelector("p");
    await act(async () => {
      image.dispatchEvent(new Event("error"));
    });
    await waitFor(() => expect(view.container.querySelector("img")).toBeNull());
    expect(view.container.textContent).toBe("shot.png");
    const text = view.container.querySelector("p");
    expect(text?.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(text).not.toBe(previous);
    expect(view.container.querySelector("span[elementtiming]")).toBeNull();
    expect(view.container.querySelector("[data-inbox-open-body]")).not.toHaveAttribute(
      "elementtiming"
    );
  } finally {
    view.unmount();
    summary.mockRestore();
    names.mockRestore();
    page.happyDOM.setURL(originalURL);
  }
});

test("a version-less image keeps eligibility pending until its existing metadata read settles", async () => {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  const answer = Promise.withResolvers<IssueReferenceSummary>();
  const summary = spyOn(api, "getIssueSummary").mockReturnValue(answer.promise);
  const view = renderWithQueries(
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody markdown="![shot.png](dispatch://CORE-1/artifact/shot-png)" />
    </InboxOpenPaintScope>
  );
  try {
    expect(view.container.textContent).toBe("shot.png");
    expect(view.container.querySelector("[data-markdown-pending]")).not.toBeNull();
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    await act(async () =>
      answer.resolve({
        documents: [
          {
            id: "artifact-shot",
            kind: "image",
            latest_version: 2,
            name: "shot.png",
            primary: false,
            slug: "shot-png",
          },
        ],
        key: "CORE-1",
        project: "CORE",
        status: "in_progress",
        title: "Core one",
      })
    );
    const image = await view.findByRole("img", { name: "shot.png" });
    expect(image).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/2");
    expect(image.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(view.container.querySelector("[data-markdown-pending]")).toBeNull();
    expect(view.container.querySelector("p[elementtiming]")).toBeNull();
    expect(summary).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    summary.mockRestore();
    page.happyDOM.setURL(originalURL);
  }
});
