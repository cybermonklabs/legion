import { afterEach, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { act, waitFor } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { inboxOpenPrefix } from "../../lib/inbox-open-end";
import { DispatchPicture } from "./DispatchPicture";
import { issueSummaryQuery } from "./reference-target";

/** The identifier of a result selected under no Inbox list (generation "0"). */
const IDENTIFIER = inboxOpenPrefix("0", "thread-1");

const VERSIONS = "/api/v1/issues/CORE-1/artifacts/shot-png/versions";

/** CORE-1's summary, listing its picture `shot.png` at `latest`. */
function summaryAt(latest: number): IssueReferenceSummary {
  return {
    documents: [
      {
        id: "artifact-shot",
        kind: "image",
        latest_version: latest,
        name: "shot.png",
        primary: false,
        slug: "shot-png",
      },
    ],
    key: "CORE-1",
    project: "CORE",
    status: "in_progress",
    title: "Core one",
  };
}

// The bytes route is same-origin: at happy-dom's `about:blank` no relative `src` resolves, so every
// picture would fail at once and fall back to its reference.
const page = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";
let getIssueSummary: Mock<typeof api.getIssueSummary>;

beforeEach(() => {
  pageBefore = location.href;
  page.happyDOM.setURL("https://dispatch.test/");
  getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(summaryAt(1));
});

afterEach(() => {
  getIssueSummary.mockRestore();
  page.happyDOM.setURL(pageBefore);
});

/** Draws a version-less picture of CORE-1's `shot.png` in `variant`, `inboxOpenTiming` its
 *  body's identifier, and answers its summary's next read with a new latest version: the
 *  picture before that version, the one after, and what the body holds once it settles. */
async function newVersion(
  variant: "block" | "inline",
  inboxOpenTiming: string | undefined
): Promise<{
  readonly before: HTMLImageElement;
  readonly after: HTMLImageElement;
  readonly settled: string;
}> {
  const view = renderWithQueries(
    <DispatchPicture
      caption="shot.png"
      inboxOpenTiming={inboxOpenTiming}
      route={{ key: "CORE-1", kind: "artifact", slug: "shot-png" }}
      variant={variant}
    />
  );
  try {
    const picture = () => {
      const image = view.container.querySelector("img");
      if (image === null) throw new Error("no picture is drawn");
      return image;
    };
    const before = await waitFor(() => {
      expect(picture()).toHaveAttribute("src", `${VERSIONS}/1`);
      return picture();
    });
    getIssueSummary.mockResolvedValue(summaryAt(2));
    await act(() =>
      view.client.invalidateQueries({ queryKey: issueSummaryQuery("CORE-1").queryKey })
    );
    const after = await waitFor(() => {
      expect(picture()).toHaveAttribute("src", `${VERSIONS}/2`);
      return picture();
    });
    await act(async () => {});
    return { after, before, settled: view.container.innerHTML };
  } finally {
    view.unmount();
  }
}

/** What a picture outside an Inbox open holds once its new version has settled. */
const SETTLED_OUTSIDE = {
  block: `<img alt="shot.png" class="not-prose inline-block h-auto w-auto max-w-full cursor-zoom-in rounded border object-contain align-bottom border-line" loading="lazy" src="${VERSIONS}/2">`,
  inline: `<img alt="" class="not-prose inline-block h-10 w-10 shrink-0 rounded border object-cover align-middle border-line" loading="lazy" src="${VERSIONS}/2"> shot.png`,
} as const;

// A browser keeps an `<img>`'s picture on screen while the source set on it loads, where a new
// `<img>` is a blank box until its picture loads.
test.each(["block", "inline"] as const)(
  "outside an Inbox open, a new version of a %s picture settles into the picture already shown",
  async (variant) => {
    const { after, before, settled } = await newVersion(variant, undefined);
    expect(settled).toBe(SETTLED_OUTSIDE[variant]);
    expect(after).toBe(before);
  }
);

// Chromium times an element's first paint only, so the new version's paint is timed on a new
// element, built with the body's identifier.
test.each(["block", "inline"] as const)(
  "in an Inbox open's scope, a new version of a %s picture is drawn in a new picture tagged with its body's identifier",
  async (variant) => {
    const { after, before } = await newVersion(variant, IDENTIFIER);
    expect(after).not.toBe(before);
    expect(after).toHaveAttribute("elementtiming", IDENTIFIER);
  }
);
