import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ReactNode } from "react";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { watchPaint } from "./painted-holders-fixture";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(warmMarkdownRenderer);

/** The identifier prefix of a result selected under no Inbox list (generation "0"). */
const PREFIX = inboxOpenPrefix("0", "thread-1");

/** The page a picture's same-origin bytes route resolves against, until the returned restore. */
function onDispatchPage(): () => void {
  const page = window as unknown as HappyDOMWindow;
  const originalURL = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  return () => page.happyDOM.setURL(originalURL);
}

const PICTURE = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";

function selected(body: ReactNode): ReactNode {
  return <InboxOpenPaintScope threadId="thread-1">{body}</InboxOpenPaintScope>;
}

function bodyOf(container: HTMLElement): HTMLElement {
  const body = container.querySelector<HTMLElement>("[data-inbox-open-body]");
  if (body === null) throw new Error("The body did not mount.");
  return body;
}

test("a version-less picture holds its body pending until its metadata read settles, then draws tagged", async () => {
  const restore = onDispatchPage();
  const answer = Promise.withResolvers<IssueReferenceSummary>();
  const summary = spyOn(api, "getIssueSummary").mockReturnValue(answer.promise);
  const view = renderWithQueries(
    selected(
      <MarkdownBody
        markdown="![shot.png](dispatch://CORE-1/artifact/shot-png)"
        taskComments={WHOLE_TEXT}
      />
    )
  );
  try {
    expect(view.container.textContent).toBe("shot.png");
    expect(view.container.querySelector("[data-markdown-pending]")).not.toBeNull();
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
    expect(image.getAttribute("elementtiming")).toStartWith(PREFIX);
    expect(image.getAttribute("elementtiming")).toBe(
      view.container.querySelector("p")?.getAttribute("elementtiming") ?? ""
    );
    expect(view.container.querySelectorAll("[data-markdown-pending]").length).toBe(0);
    expect(summary).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    summary.mockRestore();
    restore();
  }
});

for (const preservePaintedNodes of [false, true]) {
  test(`a picture in a ${preservePaintedNodes ? "preserving" : "replacing"} body is built tagged with the body's identifier, and a refresh writes no tag on an element in place`, async () => {
    const restore = onDispatchPage();
    const draw = (markdown: string) =>
      selected(
        <MarkdownBody
          markdown={markdown}
          preservePaintedNodes={preservePaintedNodes}
          taskComments={WHOLE_TEXT}
        />
      );
    const view = renderWithQueries(draw(`Opening words.\n\n${PICTURE}`));
    try {
      const body = bodyOf(view.container);
      const image = await view.findByRole("img", { name: "shot.png" });
      const identifier = body.querySelector("p")?.getAttribute("elementtiming");
      expect(identifier).toStartWith(PREFIX);
      expect(image.getAttribute("elementtiming")).toBe(identifier as string);
      const watch = watchPaint(body);
      view.rerender(draw(`Refreshed words.\n\n${PICTURE}`));
      await waitFor(() => expect(body.textContent).toBe("Refreshed words."));
      await act(async () => {});
      watch.taskEnded();
      expect(watch.retagged()).toEqual([]);
      watch.stop();
      expect(body.querySelectorAll("img").length).toBe(1);
      // A preserving paint keeps the picture's placeholder, and with it the picture.
      expect(body.querySelector("img") === image).toBe(preservePaintedNodes);
      expect(body.querySelector("img")?.getAttribute("elementtiming")).toBe(identifier as string);
    } finally {
      view.unmount();
      restore();
    }
  });
}
