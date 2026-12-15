import { afterEach, beforeAll, beforeEach, expect, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import {
  claimInboxOpenRenewal,
  InboxOpenPaintScope,
  recoverInboxOpenBodies,
} from "../../lib/inbox-open-paint";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { WHOLE_TEXT } from "./task-comments";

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
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"
      />
    </InboxOpenPaintScope>
  );
  try {
    // The picture is what the body shows, so the body's renewal tags it.
    await waitFor(() =>
      expect(view.getByRole("img", { name: "shot.png" }).getAttribute("elementtiming")).toStartWith(
        "inbox-open:thread-1:"
      )
    );
    const image = view.getByRole("img", { name: "shot.png" });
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
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="![shot.png](dispatch://CORE-1/artifact/shot-png)"
      />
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

/** The page a picture's same-origin bytes route resolves against, until the returned restore. */
function onDispatchPage(): () => void {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  return () => page.happyDOM.setURL(originalURL);
}

const PICTURE = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";

function pictureBody(markdown: string) {
  return (
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} preservePaintedNodes />
    </InboxOpenPaintScope>
  );
}

/** The next open's wait: the open before it has ended, and a new one claims renewal. */
function nextWait(): void {
  releaseRenewal?.();
  releaseRenewal = claimInboxOpenRenewal();
}

let layoutChanges = 0;
/** The rescan a result watch asks for once it has armed and finds `body` shown without a visible
 *  witness, after a page change it counted, run to the end of its batch. */
function rescan(body: Element): Promise<void> {
  layoutChanges++;
  return act(async () => recoverInboxOpenBodies([{ body }], layoutChanges));
}

function bodyOf(container: HTMLElement): HTMLElement {
  const body = container.querySelector<HTMLElement>("[data-inbox-open-body]");
  if (body === null) throw new Error("The body did not mount.");
  return body;
}

test("a refresh of a body holding a picture while no open waits keeps its img and writes no tag", async () => {
  releaseRenewal?.();
  releaseRenewal = undefined;
  const restore = onDispatchPage();
  const view = renderWithQueries(pictureBody(`Opening words.\n\n${PICTURE}`));
  try {
    const image = await view.findByRole("img", { name: "shot.png" });
    await waitFor(() => expect(view.container.textContent).toBe("Opening words."));
    view.rerender(pictureBody(`Refreshed words.\n\n${PICTURE}`));
    await waitFor(() => expect(view.container.textContent).toBe("Refreshed words."));
    await act(async () => {});
    expect(view.container.querySelectorAll("img").length).toBe(1);
    expect(view.container.querySelector("img") === image).toBe(true);
    expect(image.isConnected).toBe(true);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

test("a refresh after an earlier open renewed a body's picture keeps its img and writes no tag", async () => {
  const restore = onDispatchPage();
  const view = renderWithQueries(pictureBody(PICTURE));
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body.querySelector("img[elementtiming]")).not.toBeNull());
    const image = body.querySelector("img") as HTMLImageElement;
    releaseRenewal?.();
    releaseRenewal = undefined;
    view.rerender(pictureBody(`${PICTURE}\n\nA line the refresh added.`));
    await waitFor(() => expect(body.textContent).toBe("A line the refresh added."));
    await act(async () => {});
    expect(body.querySelectorAll("img").length).toBe(1);
    expect(body.querySelector("img") === image).toBe(true);
    expect(body.querySelector("[elementtiming]")).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

test("a picture-only body's picture is tagged while an open waits and untagged by its last release", async () => {
  const restore = onDispatchPage();
  const view = renderWithQueries(pictureBody(PICTURE));
  try {
    const body = bodyOf(view.container);
    await waitFor(() =>
      expect(body.querySelector("img")?.getAttribute("elementtiming")).toStartWith(
        "inbox-open:thread-1:"
      )
    );
    const image = body.querySelector("img") as HTMLImageElement;
    releaseRenewal?.();
    releaseRenewal = undefined;
    expect(image.hasAttribute("elementtiming")).toBe(false);
    expect(image.isConnected).toBe(true);
    expect(body.querySelector("img") === image).toBe(true);
  } finally {
    view.unmount();
    restore();
  }
});

test("a reopen of a still-mounted picture-only body renews its picture through the rescan, with no stale tag", async () => {
  const restore = onDispatchPage();
  const view = renderWithQueries(pictureBody(PICTURE));
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body.querySelector("img[elementtiming]")).not.toBeNull());
    const first = body.querySelector("img") as HTMLImageElement;
    nextWait();
    expect(body.querySelector("[elementtiming]")).toBeNull();
    await rescan(body);
    const fresh = body.querySelector("img");
    expect(fresh === first).toBe(false);
    expect(first.isConnected).toBe(false);
    expect(fresh?.getAttribute("elementtiming")).toStartWith("inbox-open:thread-1:");
    expect(bodyOf(view.container) === body).toBe(true);
  } finally {
    view.unmount();
    restore();
  }
});

test("repeated waits renew a picture-only body's picture once each and add no elements", async () => {
  const restore = onDispatchPage();
  const view = renderWithQueries(pictureBody(PICTURE));
  try {
    const body = bodyOf(view.container);
    await waitFor(() => expect(body.querySelector("img[elementtiming]")).not.toBeNull());
    const elements = body.querySelectorAll("*").length;
    let previous = body.querySelector("img");
    for (let wait = 0; wait < 3; wait++) {
      nextWait();
      await rescan(body);
      const fresh = body.querySelector("img");
      expect(fresh === previous).toBe(false);
      expect(fresh?.hasAttribute("elementtiming")).toBe(true);
      await rescan(body);
      expect(body.querySelector("img") === fresh).toBe(true);
      expect(body.querySelectorAll("*").length).toBe(elements);
      previous = fresh;
    }
    expect(body.querySelectorAll("img").length).toBe(1);
  } finally {
    view.unmount();
    restore();
  }
});

// The Inbox draws every picture in a body that replaces its HTML on each paint, so a refresh of the
// picture's own body mounts a new `img` in the base too; what must not happen is a tag.
test("a refresh of a replacing body holding a picture while no open waits writes no tag on any img", async () => {
  releaseRenewal?.();
  releaseRenewal = undefined;
  const restore = onDispatchPage();
  const draw = (markdown: string) => (
    <InboxOpenPaintScope threadId="thread-1">
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
    </InboxOpenPaintScope>
  );
  const view = renderWithQueries(draw(`Opening words.\n\n${PICTURE}`));
  const tagWrites: string[] = [];
  const observer = new MutationObserver((records) => {
    for (const record of records) {
      if (record.type === "attributes") tagWrites.push(`changed ${record.oldValue}`);
      for (const node of record.addedNodes) {
        if (node instanceof Element && node.querySelector("img[elementtiming]") !== null) {
          tagWrites.push("added");
        }
      }
    }
  });
  try {
    await view.findByRole("img", { name: "shot.png" });
    observer.observe(view.container, {
      attributeFilter: ["elementtiming"],
      attributeOldValue: true,
      childList: true,
      subtree: true,
    });
    view.rerender(draw(`Refreshed words.\n\n${PICTURE}`));
    await waitFor(() => expect(view.container.textContent).toBe("Refreshed words."));
    await act(async () => {});
    expect(view.container.querySelectorAll("img").length).toBe(1);
    expect(view.container.querySelector("[elementtiming]")).toBeNull();
    expect(tagWrites).toEqual([]);
  } finally {
    observer.disconnect();
    view.unmount();
    restore();
  }
});
