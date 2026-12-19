import { afterEach, beforeAll, beforeEach, describe, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the `error` events below are a picture failing to load, which user-event has no form for.
import { act, fireEvent, waitFor, within } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../__tests__/display-trees";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { stepPageTasks } from "../../__tests__/page-tasks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { session as listedSession } from "../../__tests__/registry-page";
import { seedChunk } from "../../__tests__/registry-states";
import { ApiError, api } from "../../api/client";
import {
  documentSummaryQuery,
  issueCollaboratorsQuery,
  issueSummaryQuery,
} from "../../api/queries";
import type {
  AskRead,
  CommentRead,
  DisplayTree,
  DocumentReferenceSummary,
  IssueCollaborators,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
} from "../../api/types";
import { TextAskBlockCard } from "../doc/AskBlockCard";
import { MarkdownBody } from "./MarkdownBody";
import { TextAskCard } from "./markdown-cards";
import * as markdownEngine from "./markdown-engine";
import { setParseDeadline, warmMarkdownRenderer } from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import {
  flushTasks,
  type InstalledParseWorker,
  installFakeParseWorker,
  restoreParseWorker,
} from "./parse-worker-fixture";
import { HeldReferenceNames } from "./RefLink";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import {
  COMMENT,
  DRAWING_CASES,
  FORMS,
  formTree,
  htmlValues,
  withoutFormComments,
} from "./task-form-drawing-fixture";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

function withQueries(children: ReactNode): ReactNode {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

/** An image document of CORE-1 whose latest version is 2, as the issue summary lists it. */
const picture: IssueReferenceSummaryDocument = {
  id: "artifact-shot",
  kind: "image",
  latest_version: 2,
  name: "shot.png",
  primary: false,
  slug: "shot-png",
};

/** CORE-1's summary read, the one read behind a reference to it or to its documents. */
function issueSummary(documents: IssueReferenceSummaryDocument[]): IssueReferenceSummary {
  return { documents, key: "CORE-1", project: "CORE", status: "in_progress", title: "Core one" };
}

// The dashboard is served from an origin, where a picture's same-origin bytes route resolves.
// happy-dom's page starts at `about:blank`, where no relative `src` resolves and every picture
// would fail at once, so these tests put the page on one. The test DOM is happy-dom's window
// (`__tests__/setup.ts` registers it), which TypeScript knows only as the DOM's.
const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";

describe("Dispatch pictures", () => {
  // Three of the rows below name a document whose slug is 2,683 characters, which puts their
  // body past `markdownWorkerThreshold` and so in the parse worker's hands. The page's own
  // `new Worker(…)` names a module this process cannot serve, so these rows drive the faked one
  // (`parse-worker-fixture.ts`) and answer it: what they prove - a long name drawn and opened -
  // is proved on the path the dashboard itself takes for a body that size.
  let worker: InstalledParseWorker;

  beforeEach(() => {
    worker = installFakeParseWorker();
    pageBefore = window.location.href;
    testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/conversation");
  });

  afterEach(() => {
    restoreParseWorker();
    testWindow.happyDOM.setURL(pageBefore);
  });

  test("a Dispatch picture at a version shows inline from its version's bytes, linked to its page", async () => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={
            "Look: ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)\n\n![](dispatch://CORE/artifact/plan-png@v3)\n\n![face.png](dispatch://agent/ses-1/artifact/face-png@v2)"
          }
        />
      )
    );

    try {
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(shot).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
      expect(shot).toHaveAttribute("loading", "lazy");
      // At its own size scaled down to the column, with no cap on its height.
      const classes = shot.className.split(" ");
      expect(classes).toEqual(
        expect.arrayContaining(["max-w-full", "w-auto", "h-auto", "object-contain"])
      );
      expect(classes.some((name) => name.startsWith("max-h-"))).toBe(false);
      expect(shot.closest("a")?.getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png?v=1");
      // A picture with no caption is named by its slug.
      const plan = within(view.container).getByRole("img", { name: "plan-png" });
      expect(plan).toHaveAttribute("src", "/api/v1/projects/CORE/artifacts/plan-png/versions/3");
      expect(plan.closest("a")?.getAttribute("href")).toBe(
        "/projects/CORE/documents/plan-png?version=3"
      );
      const face = within(view.container).getByRole("img", { name: "face.png" });
      expect(face).toHaveAttribute("src", "/api/v1/agents/ses-1/artifacts/face-png/versions/2");
      expect(face.closest("a")?.getAttribute("href")).toBe("/agents/ses-1/artifacts/face-png?v=2");
    } finally {
      view.unmount();
    }
  });

  test("a pending picture shows the words Uploading <caption>… without an img beside web and Dispatch pictures", async () => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={
            "![sending.png](pending-upload:01234567-89ab-4cde-8fab-0123456789ab) ![chart](https://example.com/a.png) ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"
          }
        />
      )
    );

    try {
      const body = within(view.container);
      const stored = await body.findByRole("img", { name: "shot.png" });
      expect(stored).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1");
      const web = body.getByRole("img", { name: "chart" });
      expect(web).toHaveAttribute("src", "https://example.com/a.png");
      const pending = body.getByRole("img", { name: "Uploading sending.png" });
      expect(pending.tagName).toBe("SPAN");
      expect(pending).toHaveAttribute("data-dispatch-pending-picture", "");
      expect(pending.textContent).toBe("Uploading sending.png…");
      expect(view.container.querySelectorAll("img")).toHaveLength(2);
    } finally {
      view.unmount();
    }
  });

  // The composer escapes a file name's brackets and backslashes so the caption stays one; a reader
  // and a screen reader still get the file's own name.
  test("an escaped caption names the picture by its file name", async () => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={
            "![face \\[1\\] back\\\\slash.png](dispatch://agent/ses-1/artifact/face-png@v1)"
          }
        />
      )
    );

    try {
      const face = await within(view.container).findByRole("img", {
        name: "face [1] back\\slash.png",
      });
      expect(face).toHaveAttribute("src", "/api/v1/agents/ses-1/artifacts/face-png/versions/1");
    } finally {
      view.unmount();
    }
  });

  test("the inline variant shows a Dispatch picture as a thumbnail beside its caption", async () => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="See ![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"
          variant="inline"
        />
      )
    );

    try {
      const link = await within(view.container).findByRole("link", { name: "shot.png" });
      const thumbnail = link.querySelector("img");
      expect(thumbnail?.getAttribute("src")).toBe(
        "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
      );
      expect(thumbnail?.className.split(" ")).toEqual(
        expect.arrayContaining(["h-10", "w-10", "object-cover"])
      );
      expect(view.container.querySelector("div")).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("a Dispatch picture that pins no version shows its latest version inline", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([picture])
    );
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="![shot.png](dispatch://CORE-1/artifact/shot-png)"
        />
      )
    );

    try {
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(shot).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/2");
      expect(shot.className.split(" ")).toContain("max-w-full");
      expect(shot.className.split(" ")).not.toContain("h-10");
      expect(shot.closest("a")?.getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png");
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a version-less picture whose latest version fails to load draws the next version", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([picture])
    );
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={queryClient}>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="![shot.png](dispatch://CORE-1/artifact/shot-png)"
        />
      </QueryClientProvider>
    );

    try {
      const v2 = await within(view.container).findByRole("img", { name: "shot.png" });
      // A picture failing to load is an `error` event, which user-event has no form for.
      fireEvent.error(v2);
      await waitFor(() =>
        expect(
          within(view.container).queryByRole("img", { name: "shot.png" })
        ).not.toBeInTheDocument()
      );
      // An upload of version 3 refreshes the summary, as its event does.
      act(() => {
        queryClient.setQueryData(
          ["issue-summary", "CORE-1"],
          issueSummary([{ ...picture, latest_version: 3 }])
        );
      });
      const v3 = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(v3).toHaveAttribute("src", "/api/v1/issues/CORE-1/artifacts/shot-png/versions/3");
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a picture line that pins no version and names a document reads as its reference", async () => {
    const notes: IssueReferenceSummaryDocument = {
      id: "artifact-notes",
      kind: "doc",
      latest_version: 4,
      name: "notes.md",
      primary: false,
      slug: "notes-md",
    };
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([notes]));
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="![notes](dispatch://CORE-1/artifact/notes-md)"
        />
      )
    );

    try {
      const link = await within(view.container).findByRole("link", { name: "notes.md" });
      expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/notes-md");
      expect(view.container.querySelector("img")).toBeNull();
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a plain click on a picture opens it at full size instead of following its link", async () => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"
        />
      )
    );

    try {
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      shot.dispatchEvent(click);
      expect(click.defaultPrevented).toBe(true);
      const lightbox = document.querySelector<HTMLDialogElement>(
        '[data-testid="picture-lightbox"]'
      );
      expect(lightbox?.open).toBe(true);
      expect(lightbox?.querySelector("img")?.getAttribute("src")).toBe(
        "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1"
      );
      lightbox?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();

      // Opened again, the layer goes with the body that opened it.
      shot.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
      expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
      view.unmount();
      expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("a plain reference whose thumbnail cannot load drops it and keeps the title", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([picture])
    );
    // A hand-written or stale reference can pin a version the server does not serve; the
    // thumbnail's load then fails, and the reference reads as its title with no broken glyph.
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="See dispatch://CORE-1/artifact/shot-png@v99"
        />
      )
    );

    try {
      const link = await within(view.container).findByRole("link", { name: "shot.png" });
      const thumbnail = await waitFor(() => {
        const image = link.querySelector("img");
        expect(image?.getAttribute("src")).toBe(
          "/api/v1/issues/CORE-1/artifacts/shot-png/versions/99"
        );
        return image as HTMLImageElement;
      });
      // A picture failing to load is an `error` event, which user-event has no form for.
      fireEvent.error(thumbnail);
      await waitFor(() => expect(link.querySelector("img")).toBeNull());
      expect(link.textContent).toBe("shot.png");
      expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/shot-png?v=99");
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a plain reference to a non-image artifact shows no thumbnail", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([{ ...picture, kind: "file", name: "notes.pdf", slug: "notes-pdf" }])
    );
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="See dispatch://CORE-1/artifact/notes-pdf"
        />
      )
    );

    try {
      const link = await within(view.container).findByRole("link", { name: "notes.pdf" });
      expect(link.querySelector("img")).toBeNull();
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a version that is no picture falls back to the reference's title", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([{ ...picture, kind: "file", name: "notes.pdf", slug: "notes-pdf" }])
    );
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="![notes](dispatch://CORE-1/artifact/notes-pdf@v1)"
        />
      )
    );

    try {
      const image = await within(view.container).findByRole("img", { name: "notes" });
      // A picture failing to load is an `error` event, which user-event has no form for.
      fireEvent.error(image);
      const link = await within(view.container).findByRole("link", { name: "notes.pdf" });
      expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/notes-pdf?v=1");
      expect(within(view.container).queryByRole("img")).not.toBeInTheDocument();
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  // A picture's source and a link's target are nodes an author named explicitly, so a document
  // whose name is past the bound text is held to (2683 characters, which a new upload's reference
  // key still holds) is drawn from its version's bytes and opened by its page, not left a
  // `dispatch://` source the browser cannot fetch or a dead link.
  test("a long-named picture is drawn and an explicit link to a long-named document opens it", async () => {
    const slug = "a".repeat(2683);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([{ ...picture, kind: "doc", name: "design.md", slug }])
    );
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "The design.",
      token: "sha256:design",
      version: 1,
      unsettled: false,
    });
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`![shot](dispatch://CORE-1/artifact/${slug}@v1)\n\nSee [design](dispatch://CORE-1/artifact/${slug}).`}
        />
      )
    );

    try {
      await act(() => worker.answer(0));
      const shot = await within(view.container).findByRole("img", { name: "shot" });
      expect(shot).toHaveAttribute("src", `/api/v1/issues/CORE-1/artifacts/${slug}/versions/1`);
      expect(shot.closest("a")?.getAttribute("href")).toBe(`/issues/CORE-1/artifacts/${slug}?v=1`);
      // The link's words are its author's, so they stay (R8); what this row reads is which
      // document a long name opens.
      const link = await within(view.container).findByRole("link", { name: "design" });
      expect(link).toHaveAttribute("href", `/issues/CORE-1/artifacts/${slug}`);
      expect(link).toHaveAttribute("data-dispatch-ref", `dispatch://CORE-1/artifact/${slug}`);
    } finally {
      getArtifactText.mockRestore();
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  // A URL left as text is text to the server's `text.Extract`, which cites a dashboard page only
  // within the bounds the graph keys: a document past them stays the URL it is, and a block past
  // them (257 bytes) is its document. A link its author wrote names its target, so it opens the
  // same long-named document.
  test("a bare dashboard URL past the bounds stays a plain link; an author's link to it still opens the document", async () => {
    const slug = "a".repeat(2683);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([
        { ...picture, kind: "doc", name: "design.md", slug },
        { ...picture, id: "artifact-plan", kind: "doc", name: "plan.md", slug: "plan-md" },
      ])
    );
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "The design.",
      token: "sha256:design",
      version: 1,
      unsettled: false,
    });
    const page = `https://dispatch.test/issues/CORE-1/artifacts/${slug}`;
    const plan = "https://dispatch.test/issues/CORE-1/artifacts/plan-md";
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Bare: ${page}\n\nSee [design](${page}) and [design](dispatch://CORE-1/artifact/${slug}).\n\nPlan: ${plan} and ${plan}#b-${"b".repeat(257)}`}
        />
      )
    );

    try {
      await act(() => worker.answer(0));
      const designs = await within(view.container).findAllByRole("link", { name: "design" });
      expect(designs).toHaveLength(2);
      for (const link of designs) {
        expect(link).toHaveAttribute("href", `/issues/CORE-1/artifacts/${slug}`);
        expect(link).toHaveAttribute("data-dispatch-ref", `dispatch://CORE-1/artifact/${slug}`);
      }
      const plans = await within(view.container).findAllByRole("link", { name: "plan.md" });
      expect(plans).toHaveLength(2);
      for (const link of plans) {
        expect(link).toHaveAttribute("href", "/issues/CORE-1/artifacts/plan-md");
        expect(link).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1/artifact/plan-md");
      }
      const bare = within(view.container).getByRole("link", { name: page });
      expect(bare).toHaveAttribute("href", page);
      expect(bare.getAttribute("data-dispatch-ref")).toBeNull();
    } finally {
      getArtifactText.mockRestore();
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  // The `dispatch://` forms of a URL left as text: an angle-bracket autolink, and a Markdown link
  // whose words are its own target, the form a document stores one in. Proof's serializer moves
  // their target into `data-dispatch-href`; they are text to the server all the same, so past the
  // bounds they stay plain, and within them they are references. A `dispatch://` link its author
  // gave words of its own still opens the long-named document.
  test("a dispatch:// URL left as text past the bounds stays plain; an author's dispatch:// link with its own words still opens", async () => {
    const slug = "a".repeat(2683);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([
        { ...picture, kind: "doc", name: "design.md", slug },
        { ...picture, id: "artifact-plan", kind: "doc", name: "plan.md", slug: "plan-md" },
      ])
    );
    const getArtifactText = spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "The design.",
      token: "sha256:design",
      version: 1,
      unsettled: false,
    });
    const long = `dispatch://CORE-1/artifact/${slug}`;
    const plan = "dispatch://CORE-1/artifact/plan-md";
    const block = `${plan}#b-${"b".repeat(257)}`;
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Angle: <${long}>\n\nSelf: [${long}](${long})\n\nBlock: <${block}>\n\nSee [design](${long}).\n\nPlan: <${plan}> and [${plan}](${plan})`}
        />
      )
    );

    try {
      await act(() => worker.answer(0));
      const designs = await within(view.container).findAllByRole("link", { name: "design" });
      expect(designs).toHaveLength(1);
      expect(designs[0]?.getAttribute("href")).toBe(`/issues/CORE-1/artifacts/${slug}`);
      expect(designs[0]?.getAttribute("data-dispatch-ref")).toBe(long);
      const plans = await within(view.container).findAllByRole("link", { name: "plan.md" });
      expect(plans).toHaveLength(2);
      for (const link of plans) {
        expect(link).toHaveAttribute("data-dispatch-ref", plan);
      }
      // Past the bounds each is its words as plain text: no link to click, and no
      // `data-dispatch-href` for the hover card (`RefPreview`'s trigger) to find.
      for (const [label, words] of [
        ["Angle:", long],
        ["Self:", long],
        ["Block:", block],
      ] as const) {
        const paragraph = within(view.container).getByText(label, { exact: false });
        expect(paragraph.textContent).toBe(`${label} ${words}`);
        expect(paragraph.querySelector("a")).toBeNull();
        expect(paragraph.querySelector("[data-dispatch-href],[data-dispatch-ref]")).toBeNull();
      }
    } finally {
      getArtifactText.mockRestore();
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a picture on another website renders as it always has", async () => {
    const view = render(
      withQueries(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="![chart](https://example.com/a.png)" />
      )
    );

    try {
      const image = await within(view.container).findByRole("img", { name: "chart" });
      expect(image).toHaveAttribute("src", "https://example.com/a.png");
      expect(image.closest("a")).toBeNull();
      expect(image.getAttribute("loading")).toBeNull();
    } finally {
      view.unmount();
    }
  });
});

test("a typed callout in a body draws its name, kind and title above its content, as a document does", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={':::callout{kind="warning" title="Read this"}\nBody text.\n:::\n'}
    />
  );

  try {
    const content = await waitFor(() => {
      const found = view.container.querySelector<HTMLElement>("[data-proof-block-content]");
      expect(found).not.toBeNull();
      return found as HTMLElement;
    });
    expect(view.container.querySelector("[data-proof-block-name]")?.textContent).toBe("callout");
    expect(view.container.querySelector("[data-proof-block-badge]")?.textContent).toBe("warning");
    expect(view.container.querySelector("[data-proof-block-title]")?.textContent).toBe("Read this");
    expect(within(content).getByText("Body text.")).toBeDefined();
    const blockId = view.container
      .querySelector('section[data-proof-block-type="callout"]')
      ?.getAttribute("data-block-id");
    expect(blockId).toBeTruthy();
    expect(view.container.textContent).not.toContain("blockId");
    expect(view.container.textContent).not.toContain(blockId as string);
    expect(view.container.textContent).not.toContain(":::callout");
  } finally {
    view.unmount();
  }
});

/** A body as the app shell draws it: under a router, with the read-only decision card the app
 *  provides for every `ask` block in a comment, ask or message body. */
function withAskCard(children: ReactNode): ReactNode {
  return (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <TextAskCard.Provider value={TextAskBlockCard}>{children}</TextAskCard.Provider>
    </MemoryRouter>
  );
}

/** The one line the card draws under a decision block a reader meets in a body. */
const textOnlyLine =
  "This question is text: it must be opened as an ask before anyone can answer it.";

/** What a reader could press to answer where the block stands: a card in a body draws none of
 *  it, so the counts below are zero. */
function answerControls(shell: HTMLElement): Element[] {
  return Array.from(shell.querySelectorAll("button, input, textarea, select"));
}

const askBody = "Which one?\n\n- A: first\n- B: second\n:::\n";

/** The `ask` shell a body drew, once it has drawn one. */
function findAskShell(container: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const shell = container.querySelector<HTMLElement>('section[data-proof-block-type="ask"]');
    expect(shell).not.toBeNull();
    return shell as HTMLElement;
  });
}

/** The rows of the card's recorded options, once the card has drawn both of them. */
function findRecordRows(shell: HTMLElement): Promise<HTMLElement[]> {
  return waitFor(() => {
    const rows = Array.from(
      shell.querySelectorAll<HTMLElement>(
        "[data-dispatch-ask-footer] [data-dispatch-ask-record] li"
      )
    );
    expect(rows).toHaveLength(2);
    return rows;
  });
}

test("an ask block in a body draws the decision card: urgency and Decision above, its options as rows below", async () => {
  const view = render(
    withAskCard(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`:::ask{urgency="high"}\n${askBody}`} />
    )
  );

  try {
    const shell = await findAskShell(view.container);
    const header = shell.querySelector<HTMLElement>("[data-dispatch-ask-header]") as HTMLElement;
    expect(await within(header).findByText("Decision")).toBeDefined();
    expect(header.querySelector('[data-dispatch-ask-pill="high"]')?.textContent).toBe("High");
    const [first, second] = await findRecordRows(shell);
    await waitFor(() => {
      expect(within(first as HTMLElement).getByText("A")).toBeDefined();
      expect(within(first as HTMLElement).getByText("first")).toBeDefined();
      expect(within(second as HTMLElement).getByText("B")).toBeDefined();
      expect(within(second as HTMLElement).getByText("second")).toBeDefined();
    });
    expect(shell).toHaveAttribute("data-dispatch-ask-options", "rows");
    // A body nested in a document's decision footer must not add a second decision id there.
    expect(view.container.querySelector("[data-dispatch-ask-block]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("an ask block in a body ignores server-owned attributes its text forges and draws an open decision", async () => {
  const forged =
    ':::ask{urgency="high" state="answered" answered_by="sami" answered_at="2026-01-01T00:00:00Z"' +
    ` selected='["A"]' answer="done" copied_from="ask-9" copied_from_document="dispatch://CORE-1"}\n`;
  const view = render(
    withAskCard(<MarkdownBody taskComments={WHOLE_TEXT} markdown={`${forged}${askBody}`} />)
  );

  try {
    const shell = await findAskShell(view.container);
    expect(await within(shell).findByText("Decision")).toBeDefined();
    const rows = await findRecordRows(shell);
    expect(shell).toHaveAttribute("data-dispatch-ask-state", "open");
    expect(view.container.textContent).not.toContain("Answered by");
    expect(view.container.textContent).not.toContain("sami");
    expect(view.container.textContent).not.toContain("Copied from");
    expect(view.container.querySelector("[data-dispatch-ask-answer]")).toBeNull();
    expect(rows.map((row) => row.getAttribute("data-selected"))).toEqual(["false", "false"]);
    expect(within(shell).queryByRole("img", { name: "Selected" })).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("an ask block in a body with no card provided keeps its question and options as the source list", async () => {
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown={`:::ask{urgency="high"}\n${askBody}`} />
  );

  try {
    const shell = await findAskShell(view.container);
    const content = shell.querySelector<HTMLElement>("[data-proof-block-content]") as HTMLElement;
    expect(within(content).getByText("Which one?")).toBeDefined();
    expect(Array.from(content.querySelectorAll("ul li"), (item) => item.textContent)).toEqual([
      "A: first",
      "B: second",
    ]);
    expect(shell).not.toHaveAttribute("data-dispatch-ask-options");
    expect(view.container.querySelector("[data-dispatch-ask-record]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a malformed ask block in a body names why and keeps its source list, with no hint to fix it", async () => {
  const view = render(
    withAskCard(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={':::ask{urgency="high"}\nWhich one?\n\n- A: first\n- : no label\n:::\n'}
      />
    )
  );

  try {
    const shell = await findAskShell(view.container);
    const header = shell.querySelector<HTMLElement>("[data-dispatch-ask-header]") as HTMLElement;
    expect(await within(header).findByText("Malformed")).toBeDefined();
    expect(within(header).getByText("Option 2 has no label")).toBeDefined();
    expect(view.container.textContent).not.toContain("re-activates");
    expect(shell).not.toHaveAttribute("data-dispatch-ask-options");
    expect(shell.querySelectorAll("[data-proof-block-content] ul li")).toHaveLength(2);
  } finally {
    view.unmount();
  }
});

test("a well-formed ask block in a body keeps its record and says the question is text", async () => {
  const view = render(
    withAskCard(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={`:::ask{urgency="high"}\n${askBody}`} />
    )
  );

  try {
    const shell = await findAskShell(view.container);
    const header = shell.querySelector<HTMLElement>("[data-dispatch-ask-header]") as HTMLElement;
    expect(await within(header).findByText("Decision")).toBeDefined();
    expect(header.querySelector('[data-dispatch-ask-pill="high"]')?.textContent).toBe("High");
    const [first, second] = await findRecordRows(shell);
    expect(within(first as HTMLElement).getByText("A")).toBeDefined();
    expect(within(second as HTMLElement).getByText("B")).toBeDefined();
    const footer = shell.querySelector<HTMLElement>("[data-dispatch-ask-footer]") as HTMLElement;
    const line = footer.querySelector<HTMLElement>("[data-dispatch-ask-text-only]");
    expect(line?.textContent).toBe(textOnlyLine);
    // The line stands under the record, which is the last thing the footer drew before it.
    expect(line?.previousElementSibling).toBe(footer.querySelector("[data-dispatch-ask-record]"));
    expect(answerControls(shell)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

// The reader opens an `ask` container on an opening line carrying no attributes, as it does on
// one carrying urgency, and draws the same card for it. The server refuses every body it opens
// one in (INFRA-1201), so this is what a reader meets in a body stored before that rule stood.
test("an ask block in a body whose opening line carries no attributes draws the card and its one line", async () => {
  const view = render(
    withAskCard(<MarkdownBody taskComments={WHOLE_TEXT} markdown={`:::ask\n${askBody}`} />)
  );

  try {
    const shell = await findAskShell(view.container);
    const header = shell.querySelector<HTMLElement>("[data-dispatch-ask-header]") as HTMLElement;
    expect(await within(header).findByText("Decision")).toBeDefined();
    const [first, second] = await findRecordRows(shell);
    expect(within(first as HTMLElement).getByText("A")).toBeDefined();
    expect(within(second as HTMLElement).getByText("B")).toBeDefined();
    const footer = shell.querySelector<HTMLElement>("[data-dispatch-ask-footer]") as HTMLElement;
    const line = footer.querySelector<HTMLElement>("[data-dispatch-ask-text-only]");
    expect(line?.textContent).toBe(textOnlyLine);
    expect(answerControls(shell)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a malformed ask block in a body says the question is text, where it drew nothing before", async () => {
  const view = render(
    withAskCard(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={':::ask{urgency="high"}\nWhich one?\n\n- A: first\n- : no label\n:::\n'}
      />
    )
  );

  try {
    const shell = await findAskShell(view.container);
    const header = shell.querySelector<HTMLElement>("[data-dispatch-ask-header]") as HTMLElement;
    expect(await within(header).findByText("Malformed")).toBeDefined();
    const footer = shell.querySelector<HTMLElement>("[data-dispatch-ask-footer]") as HTMLElement;
    await waitFor(() => {
      const line = footer.querySelector<HTMLElement>("[data-dispatch-ask-text-only]");
      expect(line?.textContent).toBe(textOnlyLine);
    });
    expect(footer.querySelector("[data-dispatch-ask-record]")).toBeNull();
    expect(view.container.textContent).not.toContain("re-activates");
    expect(answerControls(shell)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

test("a decision written inside another decision's option keeps each card in its own block", async () => {
  // The outer fence is longer than the inner one, as a typed block holding another is written:
  // the inner `:::` would close a three-colon outer block too.
  const markdown =
    '::::ask{urgency="high"}\nOuter?\n\n- A: first\n\n  :::ask\n  Inner?\n\n  - X: x\n  :::\n- B: second\n::::\n';
  const view = render(withAskCard(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />));

  try {
    const [outer, inner] = await waitFor(() => {
      const shells = Array.from(
        view.container.querySelectorAll<HTMLElement>('section[data-proof-block-type="ask"]')
      );
      expect(shells).toHaveLength(2);
      return shells as [HTMLElement, HTMLElement];
    });
    // The inner decision sits in the outer decision's first option.
    const outerContent = outer.querySelector<HTMLElement>(
      ":scope > [data-proof-block-content]"
    ) as HTMLElement;
    expect(outerContent.contains(inner)).toBe(true);
    expect(inner.closest("li")?.textContent).toContain("A: first");

    const outerFooter = outer.querySelector<HTMLElement>(
      ":scope > [data-dispatch-ask-footer]"
    ) as HTMLElement;
    const innerFooter = inner.querySelector<HTMLElement>(
      ":scope > [data-dispatch-ask-footer]"
    ) as HTMLElement;
    await waitFor(() => {
      const outerRows = Array.from(
        outerFooter.querySelectorAll<HTMLElement>("[data-dispatch-ask-record] li")
      );
      expect(outerRows).toHaveLength(2);
      expect(within(outerRows[0] as HTMLElement).getByText("A")).toBeDefined();
      expect(within(outerRows[1] as HTMLElement).getByText("B")).toBeDefined();
      const innerRows = Array.from(
        innerFooter.querySelectorAll<HTMLElement>("[data-dispatch-ask-record] li")
      );
      expect(innerRows).toHaveLength(1);
      expect(within(innerRows[0] as HTMLElement).getByText("X")).toBeDefined();
    });
    expect(within(innerFooter).queryByText("B")).not.toBeInTheDocument();
    expect(within(innerFooter).queryByText("second")).not.toBeInTheDocument();
  } finally {
    view.unmount();
  }
});

test("a container directive the schema refuses shows its fence lines and the body still formats", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"Some **bold** text\n\n:::note\nA note line\n:::\n"}
    />
  );

  try {
    expect(await within(view.container).findByText("bold", { selector: "strong" })).toBeDefined();
    const paragraphs = Array.from(view.container.querySelectorAll("p"), (p) => p.textContent);
    expect(paragraphs).toEqual(["Some bold text", ":::note", "A note line", ":::"]);
    expect(view.container.querySelector("[data-markdown-fallback]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a decision the read-only parse refuses leaves the valid decision beside it its own card", async () => {
  // A heading breaks an ask's content rule, so the read-only parse draws that block as its fence
  // lines around its content and makes no `ask` node of it; the card must still find the valid
  // decision's node, whichever side of the refused block it sits on.
  const refused = ":::ask\n## Heading\n\nWhich?\n\n- X: x\n:::\n";
  const valid = `:::ask{urgency="high"}\n${askBody}`;
  for (const markdown of [`${refused}\n${valid}`, `${valid}\n${refused}`]) {
    const view = render(
      withAskCard(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />)
    );

    try {
      const shell = await findAskShell(view.container);
      const shells = view.container.querySelectorAll('section[data-proof-block-type="ask"]');
      expect(shells).toHaveLength(1);
      // The refused block reads as its source lines, outside the one shell.
      const fence = within(view.container).getByText(":::ask", { selector: "p" });
      expect(shell.contains(fence)).toBe(false);
      const heading = within(view.container).getByText("Heading", { selector: "h2" });
      expect(heading.closest("section")).toBeNull();

      const header = shell.querySelector<HTMLElement>(
        ":scope > [data-dispatch-ask-header]"
      ) as HTMLElement;
      expect(await within(header).findByText("Decision")).toBeDefined();
      expect(header.querySelector('[data-dispatch-ask-pill="high"]')?.textContent).toBe("High");
      const footer = shell.querySelector<HTMLElement>(
        ":scope > [data-dispatch-ask-footer]"
      ) as HTMLElement;
      await waitFor(() => {
        const rows = Array.from(
          footer.querySelectorAll<HTMLElement>("[data-dispatch-ask-record] li")
        );
        expect(rows).toHaveLength(2);
        expect(within(rows[0] as HTMLElement).getByText("A")).toBeDefined();
        expect(within(rows[1] as HTMLElement).getByText("B")).toBeDefined();
      });
      expect(shell).toHaveAttribute("data-dispatch-ask-options", "rows");
      expect(within(footer).queryByText("X")).not.toBeInTheDocument();
      expect(view.container.querySelector("[data-markdown-fallback]")).toBeNull();
    } finally {
      view.unmount();
    }
  }
});

test("a Pandoc fenced div reads as text and the body still formats", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"Some **bold** text\n\n::: warning\nBody\n:::\n"}
    />
  );

  try {
    expect(await within(view.container).findByText("bold", { selector: "strong" })).toBeDefined();
    expect(view.container).toHaveTextContent("::: warning");
    expect(view.container.querySelector("[data-markdown-fallback]")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a code span containing tag-shaped text renders the literal characters with no backslashes", async () => {
  const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown="Use `<img src=x>` here" />);

  try {
    const code = await within(view.container).findByText("<img src=x>", { selector: "code" });
    expect(code.textContent).toBe("<img src=x>");
  } finally {
    view.unmount();
  }
});

// A body is not a document: its author writes what they like, and an agent's comment ends in
// Legion's `<!-- legion: … -->` footer. A body renders its Markdown all the same, never the
// literal-text fallback with every `**` showing: an HTML comment draws as nothing, as GitHub
// draws it, and any other raw HTML as its own characters.
const LEGION_FOOTER = '<!-- legion: {"session":"01HQ8F3K2M4N5P6Q7R8S9T0V","phase":"retro"} -->';

for (const [what, markdown] of [
  ["a block HTML comment", `**Retro** complete.\n\n${LEGION_FOOTER}`],
  [
    "a block of other raw HTML",
    "**Retro** complete.\n\n<details>\n<summary>Logs</summary>\n</details>",
  ],
  ["an inline HTML comment", `**Retro** complete <!-- legion: done --> today.`],
] as const) {
  test(`a body holding ${what} renders its Markdown, with no comment text and no fallback`, async () => {
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      expect(
        await within(view.container).findByText("Retro", { selector: "strong" })
      ).toBeDefined();
      expect(fallbackMark(view.container)).toBeNull();
      expect(view.container.textContent).not.toContain("<!--");
      expect(view.container.textContent).not.toContain("legion");
      expect(view.container.textContent).not.toContain("**");
    } finally {
      view.unmount();
    }
  });
}

test("a body of raw HTML shows its text literally, creates no element, and still formats", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"Before **it**:\n\n<img src=x onerror=alert(1)>\n\nAfter **it**."}
    />
  );

  try {
    expect(await within(view.container).findByText("<img src=x onerror=alert(1)>")).not.toBeNull();
    expect(view.container.querySelector("img")).toBeNull();
    expect(view.container.querySelector("script")).toBeNull();
    // The rest of the body around it is formatted, and no part of it fell back to its source.
    expect(
      Array.from(view.container.querySelectorAll("strong"), (strong) => strong.textContent)
    ).toEqual(["it", "it"]);
    await waitFor(() => expect(fallbackMark(view.container)).toBeNull());
  } finally {
    view.unmount();
  }
});

test("raw unsupported HTML renders as literal text with no element created", async () => {
  // The engine draws a block of HTML as a paragraph whose one child is that block's text as
  // inline HTML (`remarkHtmlBlockParagraphs`), so a body that is nothing but a tag parses and the
  // literal-text fallback never runs for it. What a reader sees is what it was: the characters
  // the author wrote, and no element built from them.
  for (const [markdown, tag] of [
    ["<img src=x onerror=alert(1)>", "img"],
    ["<div>y</div>", "div"],
  ] as const) {
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      expect(await within(view.container).findByText(markdown)).not.toBeNull();
      const body = view.container.firstElementChild as HTMLElement;
      expect(body.querySelector(tag)).toBeNull();
      expect(body.querySelector("p")?.textContent).toBe(markdown);
      await waitFor(() => expect(body.getAttribute("data-markdown-fallback")).toBeNull());
    } finally {
      view.unmount();
    }
  }
});

test("a clock time such as 16:25Z renders as Markdown, not as the literal-text fallback", async () => {
  // remark-directive reads `:25Z` as a text directive; refusing the whole body for it would turn
  // every agent progress note with a timestamp into raw Markdown source and leave historical spec
  // versions empty.
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"Production deploys **held** since 16:25Z.\n\n- retry at 04:20Z"}
    />
  );

  try {
    const strong = await within(view.container).findByText("held", { selector: "strong" });
    expect(strong).toBeDefined();
    expect(view.container.querySelector("li")?.textContent).toBe("retry at 04:20Z");
    expect(view.container.firstElementChild?.getAttribute("data-markdown-fallback")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a bare dispatch ask reference renders an inline link to the ask route with the ask's citation", async () => {
  await warmMarkdownRenderer();
  const askRead: AskRead = {
    ask: {
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      author: { id: "alice", kind: "user" },
      question: "Ship it?",
      question_tree: displayTree("Ship it?"),
      options: [],
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      answer: null,
      opened_event_id: 1,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
    },
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  };
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MarkdownBody taskComments={WHOLE_TEXT} markdown="see dispatch://CORE-1/ask/ask-1" />
    </QueryClientProvider>
  );

  try {
    // Until the ask is read the link shows its key and its kind, never a short form of it nor
    // the question's words; read, it names its asker.
    const link = await within(view.container).findByRole("link", { name: "CORE-1 · question" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    await waitFor(() => expect(link.textContent).toBe("CORE-1 · question by alice"));
    expect(within(view.container).getAllByRole("link")).toHaveLength(1);
    expect(getAsk).toHaveBeenCalledWith("ask-1");
  } finally {
    getAsk.mockRestore();
    view.unmount();
  }
});

test("a block reference reads as the headline of its text: the pinned version's, opening that version, or the current one, opening the block", async () => {
  await warmMarkdownRenderer();
  // The pinned link's path names the spec's slug, which the issue's summary carries: no link to
  // a block reads the full issue.
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
    issueSummary([
      { ...picture, id: "spec", kind: "doc", name: "Design.md", primary: true, slug: "design-md" },
    ])
  );
  const getIssue = spyOn(api, "getIssue");
  const node = {
    ...graphNodeFields(),
    block_id: "p1",
    changed_version: 3,
    document: "dispatch://CORE-1/spec",
    id: "CORE-1/spec#p1",
    issue_key: "CORE-1",
    kind: "block" as const,
    project: "CORE",
    ref: "dispatch://CORE-1/spec#b-p1",
    text: "Ship it on **Monday**.",
    text_tree: displayTree("Ship it on **Monday**."),
  };
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference) =>
    Promise.resolve(
      reference.endsWith("@v2")
        ? {
            edges: [],
            node: {
              ...node,
              pin: {
                ref: reference,
                state: "changed",
                text: "Ship it on Friday.",
                text_tree: displayTree("Ship it on Friday."),
                version: 2,
              },
            },
          }
        : { edges: [], node }
    )
  );
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="Now dispatch://CORE-1/spec#b-p1 and then dispatch://CORE-1/spec#b-p1@v2."
      />
    )
  );

  try {
    const current = await within(view.container).findByRole("link", { name: "Ship it on Monday." });
    expect(current).toHaveAttribute("href", "/issues/CORE-1/spec#b-p1");
    const pinned = await within(view.container).findByRole("link", { name: "Ship it on Friday." });
    await waitFor(() =>
      expect(pinned).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-md?v=2")
    );
    expect(pinned).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1/spec#b-p1@v2");
    expect(getIssue).not.toHaveBeenCalled();
  } finally {
    getReferences.mockRestore();
    getIssue.mockRestore();
    getIssueSummary.mockRestore();
    view.unmount();
  }
});

// A block of a post its author deleted is gone with the post's text, so its link keeps the words
// its author wrote: the block read answers a 404 `NOT_FOUND`, in words nothing reads, that has
// the post read for its mark, and a node that carried the post's deletion and the empty text the
// delete left would read the same. It never reads as the deleted line, which is the post's own link's
// text, nor as an empty link (`useReferenceLabel`). A block of an edited post reads as its
// citation then ` · edited`.
test("a block reference to a deleted post keeps the words its author wrote, and one to an edited post marks it", async () => {
  await warmMarkdownRenderer();
  const comment = "11111111-1111-4111-8111-111111111111";
  const block = (id: string) => `dispatch://CORE-1/comment/${comment}#b-${id}`;
  const node = (id: string, fields: Record<string, unknown>) => ({
    edges: [],
    node: {
      ...graphNodeFields(),
      block_id: id,
      id: `comment/${comment}#${id}`,
      issue_key: "CORE-1",
      kind: "block" as const,
      parent: { id: comment, kind: "comment", ref: `dispatch://CORE-1/comment/${comment}` },
      project: "CORE",
      ref: block(id),
      ...fields,
    },
  });
  const getReferences = spyOn(api, "getReferences").mockImplementation((reference) => {
    if (reference === block("b1")) {
      return Promise.resolve(
        node("b1", {
          edited_at: "2026-11-13T12:00:00Z",
          made_by: [{ id: "alice", kind: "user" }],
          text: "Keep the export at noon.",
        })
      );
    }
    if (reference === block("b2")) {
      return Promise.resolve(
        node("b2", {
          deleted_at: "2026-11-13T12:00:00Z",
          deleted_by: { id: "alice", kind: "user" },
          text: "",
        })
      );
    }
    return Promise.reject(new ApiError(404, { code: "NOT_FOUND", error: "block gone" }));
  });
  const getComment = spyOn(api, "getComment").mockResolvedValue({
    comment: {
      author: { id: "alice", kind: "user" },
      body: "",
      deleted_at: "2026-11-13T12:00:00Z",
      deleted_by: { id: "alice", kind: "user" },
      edited_at: null,
      id: comment,
      issue_key: "CORE-1",
    },
    replies: [],
  } as never);
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`One ${block("b1")}\n\nTwo ${block("b2")}\n\nThree ${block("b3")}`}
      />
    )
  );
  const link = (id: string) =>
    view.container.querySelector(`a[data-dispatch-ref="${block(id)}"]`)?.textContent;

  try {
    await waitFor(() => expect(link("b1")).toBe("CORE-1 · block of a comment by alice · edited"));
    await waitFor(() => expect(getComment).toHaveBeenCalledWith(comment));
    expect(getReferences).toHaveBeenCalledWith(block("b2"));
    expect(link("b2")).toBe(block("b2"));
    expect(link("b3")).toBe(block("b3"));
  } finally {
    getComment.mockRestore();
    getReferences.mockRestore();
    view.unmount();
  }
});

test("a dispatch reference inside a code span stays literal text, not a link", async () => {
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown="Use `dispatch://CORE-1` as the ref" />
  );

  try {
    const code = await within(view.container).findByText("dispatch://CORE-1", {
      selector: "code",
    });
    expect(code.textContent).toBe("dispatch://CORE-1");
    expect(view.container.querySelector("a")).toBeNull();
  } finally {
    view.unmount();
  }
});

// A body far from the screen holds its references' reads (`ReferenceReadsHeld`). A session's and a
// role's reference keep their portal there and draw the name the client already holds for the
// party, reading nothing: the session by its title, and a role a states read answered no session
// holds, which the issue's stored roles do not record either, as its words with no link. Every
// other reference is drawn as its author's words, with no portal, whatever the cache holds for it:
// the issue's summary is here, and no status mark is drawn.
test("a held body draws its parties by the names the client holds, and every other reference as its words", async () => {
  const sessionId = "01a1058e-f14f-7684-87eb-3dc885955551";
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(issueSummaryQuery("CORE-1").queryKey, issueSummary([]));
  seedChunk(
    client,
    [`session:${sessionId}`, "role:reviewer"],
    [listedSession(sessionId, { title: "Planner" })]
  );
  const stored: IssueCollaborators = {
    agents: [],
    issue_key: "CORE-1",
    legion_registry: "ok",
    people: [],
  };
  client.setQueryData(issueCollaboratorsQuery("CORE-1").queryKey, stored);
  const reads = [
    spyOn(api, "listAgentStates").mockRejectedValue(new Error("a held body reads no state")),
    spyOn(api, "getIssueCollaborators").mockRejectedValue(new Error("nor any stored role")),
    spyOn(api, "getIssueSummary").mockRejectedValue(new Error("nor any issue")),
  ];
  const view = render(
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ReferenceReadsHeld.Provider value={true}>
          <MarkdownBody
            markdown={`Ask [@Old name](dispatch://agent/${sessionId}) and dispatch://role/reviewer about dispatch://CORE-1.`}
            source={{ id: "comment-1", issue: "CORE-1", kind: "comment" }}
            taskComments={WHOLE_TEXT}
          />
        </ReferenceReadsHeld.Provider>
      </MemoryRouter>
    </QueryClientProvider>
  );
  try {
    const mention = await within(view.container).findByRole("link", { name: "@Planner" });
    expect(mention).toHaveAttribute("href", `/agents/${sessionId}/live`);
    await waitFor(() =>
      expect(
        view.container.querySelector('[data-dispatch-missing="dispatch://role/reviewer"]')
      ).not.toBeNull()
    );
    const issue = within(view.container).getByRole("link", { name: "dispatch://CORE-1" });
    expect(issue.querySelector("svg[data-status-glyph]")).toBeNull();
    expect((view.container.textContent ?? "").replace(/\s+/g, " ").trim()).toBe(
      "Ask @Planner and dispatch://role/reviewer about dispatch://CORE-1."
    );
    expect(reads.map((read) => read.mock.calls.length)).toEqual([0, 0, 0]);
  } finally {
    view.unmount();
    for (const read of reads) read.mockRestore();
  }
});

test("an external URL unrelated to the app renders as an ordinary link", async () => {
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown="See https://example.com/docs for details" />
  );

  try {
    const link = await within(view.container).findByRole("link", {
      name: "https://example.com/docs",
    });
    expect(link).toHaveAttribute("href", "https://example.com/docs");
    expect(link).not.toHaveAttribute("data-dispatch-ref");
  } finally {
    view.unmount();
  }
});

// An email standing in text outside a `dispatch://` address is linked as before: the step that
// keeps an address whole (`@legion/proof-editor`'s `whole-addresses.ts`) puts back as text only a
// link that starts inside an address, so a dot or a hyphen in the local part cuts nothing here.
test("a bare email in text renders as a link to its mailto: address", async () => {
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown="Mail john.doe@example.com for details" />
  );

  try {
    const link = await within(view.container).findByRole("link", {
      name: "john.doe@example.com",
    });
    expect(link).toHaveAttribute("href", "mailto:john.doe@example.com");
  } finally {
    view.unmount();
  }
});

test("two references in one body each resolve their own inline link and title, reading only what each shows", async () => {
  await warmMarkdownRenderer();
  const askRead: AskRead = {
    ask: {
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      author: { id: "alice", kind: "user" },
      question: "Ship it?",
      question_tree: displayTree("Ship it?"),
      options: [],
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      answer: null,
      opened_event_id: 1,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
    },
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  };
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead);
  const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
    id: "artifact-1",
    kind: "doc",
    latest_version: 4,
    name: "Runbook.md",
    project: "CORE",
    slug: "runbook-md",
  });
  const getIssue = spyOn(api, "getIssue");
  const getIssueSummary = spyOn(api, "getIssueSummary");
  const getArtifactText = spyOn(api, "getArtifactText");
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="Compare dispatch://CORE-1/ask/ask-1 with dispatch://CORE/artifact/runbook-md"
      />
    </QueryClientProvider>
  );

  try {
    const askLink = await within(view.container).findByRole("link", {
      name: "CORE-1 · question by alice",
    });
    const documentLink = await within(view.container).findByRole("link", { name: "Runbook.md" });
    expect(askLink).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    expect(documentLink).toHaveAttribute("href", "/projects/CORE/documents/runbook-md");
    expect(within(view.container).getAllByRole("link")).toHaveLength(2);
    expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "runbook-md");
    // An ask link reads its ask alone, and an inline document link shows no text, so reads none.
    expect(getIssue).not.toHaveBeenCalled();
    expect(getIssueSummary).not.toHaveBeenCalled();
    expect(getArtifactText).not.toHaveBeenCalled();
  } finally {
    getArtifactText.mockRestore();
    getIssueSummary.mockRestore();
    getIssue.mockRestore();
    getProjectDocumentSummary.mockRestore();
    getAsk.mockRestore();
    view.unmount();
  }
});

test("inline bodies retain code marks in every paragraph and never link their literal references", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"First `one`.\n\nSecond `dispatch://CORE-1`.\n\n- Third `three`"}
      variant="inline"
    />
  );
  try {
    await waitFor(() => expect(view.container.querySelectorAll("code")).toHaveLength(3));
    expect([...view.container.querySelectorAll("code")].map((code) => code.textContent)).toEqual([
      "one",
      "dispatch://CORE-1",
      "three",
    ]);
    expect(view.container.querySelector("a")).toBeNull();
    expect(view.container.textContent).toBe("First one. Second dispatch://CORE-1. Third three");
  } finally {
    view.unmount();
  }
});

for (const [name, markdown, language] of [
  ["unmarked code", "```\nplain\n```", null],
  ["frontmatter", "---\ntitle: Plain\n---\n", null],
  ["raw language", "```TypeScript\nconst n = 1\n```", "TypeScript"],
] as const) {
  test(`compact ${name} keeps only a nonempty authored language attribute`, async () => {
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} variant="inline" />
    );
    try {
      await waitFor(() => expect(view.container.querySelector("code")).not.toBeNull());
      expect(view.container.querySelector("code")?.getAttribute("data-language")).toBe(language);
    } finally {
      view.unmount();
    }
  });
}

test("a hand-authored Markdown link to a dispatch:// target resolves through data-dispatch-href", async () => {
  await warmMarkdownRenderer();
  const askRead: AskRead = {
    ask: {
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      id: "ask-1",
      issue_key: "CORE-1",
      kind: "question",
      author: { id: "alice", kind: "user" },
      question: "Ship it?",
      question_tree: displayTree("Ship it?"),
      options: [],
      multiple: false,
      urgency: "med",
      anchor: null,
      state: "open",
      answer: null,
      opened_event_id: 1,
      created_at: "2026-09-09T00:00:00Z",
      edited_at: null,
    },
    answers: [],
    edits: [],
    claimant: null,
    followers: [],
    route: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    replies: [],
  };
  const getAsk = spyOn(api, "getAsk").mockResolvedValue(askRead);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // @legion/proof-editor's Markdown link serializer sanitizes a dispatch:// href to "" (Milkdown
  // only allows http/https/mailto/tel/ftp) and carries the real target in data-dispatch-href
  // instead; this goes through the real parseMarkdown + DOMSerializer pipeline, not an injected
  // anchor, to prove that attribute is what MarkdownBody actually resolves against.
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="see [the ask](dispatch://CORE-1/ask/ask-1) for details"
      />
    </QueryClientProvider>
  );

  try {
    // The link's words are its author's and stay so; what this row reads is that the target
    // behind `data-dispatch-href` is the one resolved and read.
    const link = await within(view.container).findByRole("link", { name: "the ask" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    expect(link).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1/ask/ask-1");
    expect(getAsk).toHaveBeenCalledWith("ask-1");
  } finally {
    getAsk.mockRestore();
    view.unmount();
  }
});

describe("The names a body's links read, with the engine's chunk held", () => {
  // A page draws in at most two waves of reads even where the engine's chunk arrives after the
  // reads sent beside a body have answered: what the body's links read goes out in the commit
  // that mounts it, read from its own text, so the links the engine draws later find it read and
  // send nothing of their own. This file loads the engine before its first row, so each row here
  // holds every body's render instead, as `NodeRow.drawn.test.tsx` stands a pending load in for
  // its own.
  function holdEngine(): { release: () => Promise<void>; restore: () => void } {
    const own = markdownEngine.renderWithEngine;
    const chunk = Promise.withResolvers<void>();
    const held = spyOn(markdownEngine, "renderWithEngine").mockImplementation(
      (markdown, tree, softBreaks, rawHtml, rendered, options) => {
        let cancel: (() => void) | undefined;
        let cancelled = false;
        void chunk.promise.then(() => {
          if (!cancelled) {
            cancel = own(markdown, tree, softBreaks, rawHtml, rendered, options);
          }
        });
        return () => {
          cancelled = true;
          cancel?.();
        };
      }
    );
    return {
      release: async () => {
        await act(async () => {
          chunk.resolve();
        });
      },
      restore: () => held.mockRestore(),
    };
  }

  /** Each issue's summary, as the read behind a reference to it or to its spec answers it. */
  function summaryOf(key: string): IssueReferenceSummary {
    return { ...issueSummary([]), key };
  }

  /** CORE's runbook, as the read behind a reference to a project document answers it. */
  const runbook: DocumentReferenceSummary = {
    id: "artifact-1",
    kind: "doc",
    latest_version: 4,
    name: "Runbook.md",
    project: "CORE",
    slug: "runbook-md",
  };

  test("a body reads the name of each address it cites before it draws, and its links read neither again once it does", async () => {
    const markdown = "Read dispatch://CORE-1/spec and dispatch://CORE/artifact/runbook-md first.";
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue(
      runbook
    );
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />);
    try {
      await waitFor(() => {
        expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
        expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "runbook-md");
      });
      expect(
        view.container.querySelector("a"),
        "the body drew a link before the engine"
      ).toBeNull();
      await engine.release();
      const spec = await within(view.container).findByRole("link", { name: "Core one" });
      expect(spec).toHaveAttribute("href", "/issues/CORE-1/spec");
      const document = await within(view.container).findByRole("link", { name: "Runbook.md" });
      expect(document).toHaveAttribute("href", "/projects/CORE/documents/runbook-md");
      expect(getIssueSummary).toHaveBeenCalledTimes(1);
      expect(getProjectDocumentSummary).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      engine.restore();
      getProjectDocumentSummary.mockRestore();
      getIssueSummary.mockRestore();
    }
  });

  test("an address in a code span or in a link's own words reads nothing, before the body draws or after", async () => {
    const markdown =
      "Not `dispatch://CORE-2/spec`, nor [dispatch://CORE-3/spec](https://example.com/notes), but dispatch://CORE-1/spec.";
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key);
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />);
    try {
      await waitFor(() => expect(asked()).toEqual(["CORE-1"]));
      await engine.release();
      await within(view.container).findByRole("link", { name: "Core one" });
      expect(
        within(view.container).getByText("dispatch://CORE-2/spec", { selector: "code" })
      ).toBeTruthy();
      expect(
        within(view.container).getByRole("link", { name: "dispatch://CORE-3/spec" })
      ).toHaveAttribute("href", "https://example.com/notes");
      expect(asked()).toEqual(["CORE-1"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // A link whose words its author wrote keeps them, so it reads its target and none of the reads
  // a citation names a post by: for a comment on a project document, the document's summary.
  test("a worded link reads its target before the body draws, and none of what a citation names its post by", async () => {
    const comment = "11111111-1111-4111-8111-111111111111";
    const markdown = `See [the note](dispatch://CORE/artifact/runbook-md/comment/${comment}) today.`;
    const tree = displayTree(markdown);
    const getComment = spyOn(api, "getComment").mockReturnValue(
      Promise.withResolvers<CommentRead>().promise
    );
    const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue(
      runbook
    );
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />);
    try {
      await waitFor(() => expect(getComment).toHaveBeenCalledWith(comment));
      expect(
        view.container.querySelector("a"),
        "the body drew a link before the engine"
      ).toBeNull();
      await engine.release();
      await within(view.container).findByRole("link", { name: "the note" });
      expect(getComment).toHaveBeenCalledTimes(1);
      expect(getProjectDocumentSummary).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      engine.restore();
      getProjectDocumentSummary.mockRestore();
      getComment.mockRestore();
    }
  });

  // A body far from the screen holds its links' reads (`ReferenceReadsHeld`), which read nothing
  // there, so it mounts no early read for them and builds no read of their targets. Once its hold
  // ends after its paint has landed, its links make their own reads and no early read stands
  // beside them, as a body never held keeps none once it has drawn; a text handed to it after that
  // reads its links before the engine draws them, as any body's does.
  test("a held body mounts no early read, and once its hold ends mounts one only for a text it has not painted", async () => {
    const markdown = "Read dispatch://CORE/artifact/runbook-md first.";
    const next = "Then read dispatch://CORE/artifact/handbook-md.";
    const handbook: DocumentReferenceSummary = {
      ...runbook,
      id: "artifact-2",
      name: "Handbook.md",
      slug: "handbook-md",
    };
    const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockImplementation(
      async (_project, slug) => (slug === handbook.slug ? handbook : runbook)
    );
    const heldClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const ownClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    /** How many mounted readers observe the read of `slug`'s summary in `client`; undefined where
     *  no reader built that read. */
    const observers = (client: QueryClient, slug: string) =>
      client
        .getQueryCache()
        .find({ queryKey: documentSummaryQuery("CORE", slug).queryKey })
        ?.getObserversCount();
    const body = (client: QueryClient, held: boolean, text: string) => (
      <QueryClientProvider client={client}>
        <ReferenceReadsHeld.Provider value={held}>
          <MarkdownBody markdown={text} taskComments={WHOLE_TEXT} tree={displayTree(text)} />
        </ReferenceReadsHeld.Provider>
      </QueryClientProvider>
    );
    let engine = holdEngine();
    const heldView = render(body(heldClient, true, markdown));
    const ownView = render(body(ownClient, false, markdown));
    try {
      await waitFor(() =>
        expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "runbook-md")
      );
      expect(
        observers(heldClient, "runbook-md"),
        "the held body built no read of its link's target"
      ).toBeUndefined();
      await engine.release();
      await within(ownView.container).findByRole("link", { name: "Runbook.md" });
      await waitFor(() =>
        expect(heldView.container.textContent).toContain("dispatch://CORE/artifact/runbook-md")
      );
      expect(observers(heldClient, "runbook-md"), "nor once its paint landed").toBeUndefined();
      const drawn = observers(ownClient, "runbook-md");
      expect(drawn, "the body never held reads its link's target").toBeGreaterThan(0);

      heldView.rerender(body(heldClient, false, markdown));
      await within(heldView.container).findByRole("link", { name: "Runbook.md" });
      expect(
        observers(heldClient, "runbook-md"),
        "its links' own reads alone, as the body never held has once it drew"
      ).toBe(drawn);

      engine.restore();
      engine = holdEngine();
      heldView.rerender(body(heldClient, false, next));
      await waitFor(() =>
        expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "handbook-md")
      );
      expect(
        within(heldView.container).queryByRole("link", { name: "Handbook.md" }),
        "the new text's link was read before the engine drew it"
      ).toBeNull();
      await engine.release();
      await within(heldView.container).findByRole("link", { name: "Handbook.md" });
    } finally {
      heldView.unmount();
      ownView.unmount();
      engine.restore();
      getProjectDocumentSummary.mockRestore();
    }
  });

  // A host that names every reference its words cite (`HeldReferenceNames`, a row of the issue
  // page) reads no target for a link it draws, so its body reads none before the engine either.
  test("a body whose host names its references reads no name, where a body beside it does", async () => {
    const heldMarkdown = "Held: dispatch://CORE-2/spec.";
    const ownMarkdown = "Read: dispatch://CORE-1/spec.";
    const heldTree = displayTree(heldMarkdown);
    const ownTree = displayTree(ownMarkdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key);
    const engine = holdEngine();
    const view = render(
      <>
        <div data-testid="held">
          <HeldReferenceNames.Provider value={() => undefined}>
            <MarkdownBody markdown={heldMarkdown} taskComments={WHOLE_TEXT} tree={heldTree} />
          </HeldReferenceNames.Provider>
        </div>
        <MarkdownBody markdown={ownMarkdown} taskComments={WHOLE_TEXT} tree={ownTree} />
      </>
    );
    try {
      await waitFor(() => expect(asked()).toEqual(["CORE-1"]));
      await engine.release();
      await within(view.container).findByRole("link", { name: "Core one" });
      await within(view.getByTestId("held")).findByRole("link", {
        name: "dispatch://CORE-2/spec",
      });
      expect(asked()).toEqual(["CORE-1"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // A reference-style link resolves to the link its definition names, so the address its words
  // hold is the link's words and reads nothing, and a definition draws nothing at all. A body
  // with a tree reads its links from the tree, which has resolved them; one with none, from its
  // markdown, which cannot say which brackets are links, so it reads none of their words.
  test("a reference-style link's words and a link reference definition read nothing, before the body draws or after", async () => {
    const markdown = [
      "See [dispatch://CORE-2/spec][notes], [dispatch://CORE-3/spec][] and dispatch://CORE-1/spec.",
      "",
      "[notes]: https://example.com/notes",
      "[dispatch://CORE-3/spec]: https://example.com/other",
      "[unused]: dispatch://CORE-4/spec",
    ].join("\n");
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key);
    const engine = holdEngine();
    const view = render(
      <>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />
      </>
    );
    try {
      await waitFor(() => expect(asked()).toEqual(["CORE-1"]));
      await engine.release();
      expect(await within(view.container).findAllByRole("link", { name: "Core one" })).toHaveLength(
        2
      );
      for (const link of within(view.container).getAllByRole("link", {
        name: "dispatch://CORE-2/spec",
      })) {
        expect(link).toHaveAttribute("href", "https://example.com/notes");
      }
      expect(asked()).toEqual(["CORE-1"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // A body draws an HTML comment as nothing (`rawHtml: "text"`), as the `<!-- legion: … -->`
  // footer an agent appends is drawn, so an address inside one reads nothing. A stored body's
  // tree has dropped every comment; one with no tree is read from its markdown.
  test("an address in an HTML comment reads nothing, before the body draws or after", async () => {
    const markdown = [
      "Read dispatch://CORE-1/spec <!-- not dispatch://CORE-2/spec --> first.",
      "",
      "<!-- legion: dispatch://CORE-3/spec -->",
    ].join("\n");
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key);
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />);
    try {
      await waitFor(() => expect(asked()).toEqual(["CORE-1"]));
      await engine.release();
      await within(view.container).findByRole("link", { name: "Core one" });
      expect(view.container.textContent).not.toContain("CORE-2");
      expect(asked()).toEqual(["CORE-1"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // A link whose words are nothing but an HTML comment has no words once the paint has drawn the
  // comment as nothing, so no link is drawn and its address is drawn nowhere: it reads nothing.
  test("a link whose words are only an HTML comment reads nothing, before the body draws or after", async () => {
    const markdown = "[<!-- note -->](dispatch://CORE-1/spec)";
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key);
    const engine = holdEngine();
    const view = render(
      <>
        <div data-testid="comment">
          <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />
        </div>
        <MarkdownBody markdown="Read dispatch://CORE-2/spec." taskComments={WHOLE_TEXT} />
      </>
    );
    try {
      await waitFor(() => expect(asked()).toEqual(["CORE-2"]));
      await engine.release();
      await within(view.container).findByRole("link", { name: "Core one" });
      expect(within(view.getByTestId("comment")).queryByRole("link")).toBeNull();
      expect(asked()).toEqual(["CORE-2"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // Formatting over some of a link's words makes them its author's words, whatever they spell
  // (`@legion/contracts`'s `referenceReading`), so a mention written so is its words: a person
  // opens no page, so the link is drawn as those words, and nothing reads Dispatch's people for
  // it, from the tree or from the markdown.
  test("a mention whose words are formatted in part reads nothing, before the body draws or after", async () => {
    const markdown =
      "Ask [@ali*ce*](dispatch://person/alice@example.com) about dispatch://CORE-1/spec.";
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const listUsers = spyOn(api, "listUsers").mockResolvedValue([]);
    const engine = holdEngine();
    const view = render(
      <>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />
      </>
    );
    try {
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
      expect(listUsers).not.toHaveBeenCalled();
      await engine.release();
      expect(await within(view.container).findAllByRole("link", { name: "Core one" })).toHaveLength(
        2
      );
      expect(view.container.textContent).toContain("Ask @alice about");
      expect(listUsers).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      engine.restore();
      listUsers.mockRestore();
      getIssueSummary.mockRestore();
    }
  });

  // A link its author wrote to a page of this dashboard by its path names that page's reference,
  // read against the page's own origin (`nodeRouteFromHref`), so it reads its target before the
  // body draws as a link to a `dispatch://` address does.
  test("a link to a dashboard path reads its target before the body draws, and not again once it does", async () => {
    const before = window.location.href;
    testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-9/conversation");
    const markdown = "Read [the spec](/issues/CORE-1/spec) first.";
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />);
    try {
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
      expect(
        view.container.querySelector("a"),
        "the body drew a link before the engine"
      ).toBeNull();
      await engine.release();
      const spec = await within(view.container).findByRole("link", { name: /the spec/ });
      expect(spec).toHaveAttribute("href", "/issues/CORE-1/spec");
      expect(getIssueSummary).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
      testWindow.happyDOM.setURL(before);
    }
  });

  // A body with no tree reads a link before it draws only where the link pass would link the
  // link's address standing as text, should the parser draw no link of it: a path it would not.
  // So a link to a dashboard path inside a block of raw HTML, which the body draws as its
  // characters, reads nothing, before the body draws or after.
  test("a link to a dashboard path inside raw HTML reads nothing, before the body draws or after", async () => {
    const before = window.location.href;
    testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-9/conversation");
    const markdown = ["<div>", "See [the runbook](/projects/CORE/documents/runbook-md)."].join(
      "\n"
    );
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue(
      runbook
    );
    const engine = holdEngine();
    const view = render(
      <>
        <div data-testid="html">
          <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} />
        </div>
        <MarkdownBody markdown="Read dispatch://CORE-1/spec." taskComments={WHOLE_TEXT} />
      </>
    );
    try {
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-1"));
      expect(getProjectDocumentSummary).not.toHaveBeenCalled();
      await engine.release();
      await within(view.container).findByRole("link", { name: "Core one" });
      const html = view.getByTestId("html");
      expect(html.textContent).toContain("[the runbook](/projects/CORE/documents/runbook-md)");
      expect(within(html).queryByRole("link")).toBeNull();
      expect(getProjectDocumentSummary).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      engine.restore();
      getProjectDocumentSummary.mockRestore();
      getIssueSummary.mockRestore();
      testWindow.happyDOM.setURL(before);
    }
  });

  // A tag of raw HTML is drawn as its characters, and an address that stands in one of its
  // attributes is linked where it stands, as any address in text is: so the link the engine draws
  // of it reads its target's name, and that read goes out before the body draws, beside the read
  // of an address that stands in the text after the tag.
  test("an address in an attribute of a tag of raw HTML reads its name before the body draws, as its link does after", async () => {
    const markdown = '<a href="dispatch://CORE-2/spec">the plan</a> and dispatch://CORE-1/spec.';
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key).sort();
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />);
    try {
      await waitFor(() => expect(asked()).toContain("CORE-1"));
      expect(asked(), "the names read before the engine draws the body").toEqual([
        "CORE-1",
        "CORE-2",
      ]);
      await engine.release();
      await waitFor(() =>
        expect(
          [...view.container.querySelectorAll("a")].map((link) => link.getAttribute("href"))
        ).toEqual(["/issues/CORE-2/spec", "/issues/CORE-1/spec"])
      );
      expect(asked(), "each name is read once").toEqual(["CORE-1", "CORE-2"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // The inline variant draws every block with its marks (`paintInlineMarkdown`), a later block as
  // its first is: each worded link is the link it is, so its target is read before the engine
  // draws the body, and an address in a link's own words is those words, which read nothing.
  test("an inline body reads the links of every block it draws before it draws, each once, and its links read nothing more", async () => {
    const markdown = [
      "See [the plan](dispatch://CORE-7/spec) now.",
      "",
      "Then [see dispatch://CORE-1/spec](https://example.com/notes) and [the other](dispatch://CORE-8/spec).",
    ].join("\n");
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) =>
      summaryOf(key)
    );
    const asked = () => getIssueSummary.mock.calls.map(([key]) => key).sort();
    const engine = holdEngine();
    const view = render(
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} variant="inline" />
    );
    try {
      await waitFor(() => expect(asked()).toEqual(["CORE-7", "CORE-8"]));
      expect(
        view.container.querySelector("a"),
        "the body drew a link before the engine"
      ).toBeNull();
      await engine.release();
      const plan = await within(view.container).findByRole("link", { name: /the plan/ });
      expect(plan).toHaveAttribute("href", "/issues/CORE-7/spec");
      const other = await within(view.container).findByRole("link", { name: /the other/ });
      expect(other).toHaveAttribute("href", "/issues/CORE-8/spec");
      expect(
        within(view.container).getByRole("link", { name: "see dispatch://CORE-1/spec" })
      ).toHaveAttribute("href", "https://example.com/notes");
      expect(asked()).toEqual(["CORE-7", "CORE-8"]);
    } finally {
      view.unmount();
      engine.restore();
      getIssueSummary.mockRestore();
    }
  });

  // Under a host that names every reference (`HeldReferenceNames`) a link reads no target of its
  // own, but the href of a pinned block of a spec still waits on the issue's summary, which names
  // the spec's slug the version opens under (`useReferenceHref`): that read goes out before the
  // body draws, and no other does.
  test("under a host that names its references, a pinned block of a spec reads the summary its href waits on before the body draws, and nothing else", async () => {
    const markdown = "Held: dispatch://CORE-2/spec#b-p1@v3.";
    const tree = displayTree(markdown);
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
      ...issueSummary([
        {
          ...picture,
          id: "spec",
          kind: "doc",
          name: "Design.md",
          primary: true,
          slug: "design-md",
        },
      ]),
      key,
    }));
    const getReferences = spyOn(api, "getReferences").mockImplementation(
      () => Promise.withResolvers<never>().promise
    );
    const engine = holdEngine();
    const view = render(
      <HeldReferenceNames.Provider value={() => undefined}>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
      </HeldReferenceNames.Provider>
    );
    try {
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalledWith("CORE-2"));
      await engine.release();
      const link = await within(view.container).findByRole("link", {
        name: "dispatch://CORE-2/spec#b-p1@v3",
      });
      await waitFor(() =>
        expect(link).toHaveAttribute("href", "/issues/CORE-2/artifacts/design-md?v=3")
      );
      expect(getIssueSummary).toHaveBeenCalledTimes(1);
      expect(getReferences).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      engine.restore();
      getReferences.mockRestore();
      getIssueSummary.mockRestore();
    }
  });

  // A document stores an autolink written as code as a link whose words are its own address in
  // code, which reads as its target's name (`@legion/contracts`'s `referenceReading`): the words
  // are the tree's, as the paint draws them, so a comment's address written so reads the
  // citation that names the comment, its document's summary among it, before the body draws.
  test("a link whose words are its own address in code reads its target's citation before the body draws", async () => {
    const comment = "11111111-1111-4111-8111-111111111111";
    const address = `dispatch://CORE/artifact/runbook-md/comment/${comment}`;
    const markdown = `See [\`${address}\`](${address}) today.`;
    const tree = displayTree(markdown);
    const getComment = spyOn(api, "getComment").mockReturnValue(
      Promise.withResolvers<CommentRead>().promise
    );
    const getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue(
      runbook
    );
    const engine = holdEngine();
    const view = render(<MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />);
    try {
      await waitFor(() => {
        expect(getComment).toHaveBeenCalledWith(comment);
        expect(getProjectDocumentSummary).toHaveBeenCalledWith("CORE", "runbook-md");
      });
      expect(
        view.container.querySelector("a"),
        "the body drew a link before the engine"
      ).toBeNull();
      await engine.release();
      await within(view.container).findByRole("link");
      expect(getComment).toHaveBeenCalledTimes(1);
      expect(getProjectDocumentSummary).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      engine.restore();
      getProjectDocumentSummary.mockRestore();
      getComment.mockRestore();
    }
  });
});

// The live view hands each streamed delta to the same body as a longer `markdown`: the body
// re-parses it, so syntax that has closed since the last delta formats, and nothing stays frozen
// at the first delta's text.
test("a body re-renders when its text grows, formatting what has closed since", async () => {
  const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown="**Bo" />);
  try {
    await waitFor(() => expect(view.container.textContent).toBe("**Bo"));
    view.rerender(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={"**Bold** so far\n\n- first\n- sec"} />
    );
    await waitFor(() => expect(view.container.querySelector("strong")?.textContent).toBe("Bold"));
    expect(Array.from(view.container.querySelectorAll("li"), (item) => item.textContent)).toEqual([
      "first",
      "sec",
    ]);
    expect(view.container.textContent).not.toContain("**");
    view.rerender(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={"**Bold** so far\n\n- first\n- second"} />
    );
    await waitFor(() =>
      expect(view.container.querySelectorAll("li")[1]?.textContent).toBe("second")
    );
  } finally {
    view.unmount();
  }
});

// Each list is parted from the next by a plain paragraph, so each parses as its own list.
test("a task item draws one disabled checkbox, ticked as its source is, in every list shape", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={[
        "- [x] done\n- [ ] todo",
        "Loose:",
        "- [x] loose\n\n  second para",
        "Ordered:",
        "1. [x] one\n2. [ ] two",
        "Nested:",
        "- [x] parent\n  - [ ] child",
        "Mixed:",
        "- plain\n- [x] mixed",
      ].join("\n\n")}
    />
  );

  try {
    const tasks = await waitFor(() => {
      const found = Array.from(
        view.container.querySelectorAll<HTMLLIElement>('li[data-item-type="task"]')
      );
      expect(found).toHaveLength(8);
      return found;
    });
    const taskStartingWith = (text: string): HTMLLIElement => {
      const item = tasks.find((task) => task.textContent?.startsWith(text));
      if (item === undefined) {
        throw new Error(`No task item starts with "${text}".`);
      }
      return item;
    };
    // A box belongs to the item it sits closest to, so a parent's count leaves out its child's.
    const ownBoxes = (item: HTMLLIElement): HTMLInputElement[] =>
      Array.from(item.querySelectorAll<HTMLInputElement>("input")).filter(
        (box) => box.closest("li") === item
      );

    for (const item of tasks) {
      const boxes = ownBoxes(item);
      expect(boxes).toHaveLength(1);
      const [box] = boxes;
      expect(box?.type).toBe("checkbox");
      expect(box?.disabled).toBe(true);
      expect(box?.checked).toBe(item.getAttribute("data-checked") === "true");
    }
    expect(tasks.map((item) => ownBoxes(item)[0]?.checked)).toEqual([
      true,
      false,
      true,
      true,
      false,
      true,
      false,
      true,
    ]);

    const plain = Array.from(view.container.querySelectorAll("li")).find(
      (item) => item.textContent === "plain"
    );
    expect(plain?.hasAttribute("data-item-type")).toBe(false);
    expect(plain?.querySelector("input")).toBeNull();

    // A tight item's paragraph is unwrapped with its box in it: box and words sit in the item.
    for (const text of ["done", "todo", "one", "two", "child", "mixed"]) {
      const item = taskStartingWith(text);
      expect(item.querySelector("p")).toBeNull();
      expect(Array.from(item.childNodes, (node) => node.nodeName)).toEqual(["INPUT", "#text"]);
      expect(item.lastChild?.textContent).toBe(text);
    }

    // A loose or nested item keeps its paragraphs; the box leads the first one.
    for (const text of ["loose", "parent"]) {
      const item = taskStartingWith(text);
      const paragraph = item.firstElementChild;
      expect(paragraph?.tagName).toBe("P");
      expect(paragraph?.firstChild).toBe(ownBoxes(item)[0] ?? null);
      expect(paragraph?.textContent).toBe(text);
    }
  } finally {
    view.unmount();
  }
});

test.each([
  ["replaces painted blocks by default", undefined],
  ["retains painted blocks when opted in", true],
] as const)("%s", async (_name, preservePaintedNodes) => {
  const opening = "Already on screen.";
  const next = "Added in the next paint.";
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={opening}
      preservePaintedNodes={preservePaintedNodes}
    />
  );
  try {
    const first = await view.findByText(opening);
    view.rerender(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`${opening}\n\n${next}`}
        preservePaintedNodes={preservePaintedNodes}
      />
    );
    await view.findByText(next);
    if (preservePaintedNodes) {
      expect(view.getByText(opening)).toBe(first);
    } else {
      expect(view.getByText(opening)).not.toBe(first);
      expect(first.isConnected).toBe(false);
    }
  } finally {
    view.unmount();
  }
});

test("preserves unchanged nested task items and reference portals as the list grows", async () => {
  const summary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
    id: "artifact-1",
    kind: "doc",
    latest_version: 4,
    name: "Runbook.md",
    project: "CORE",
    slug: "runbook-md",
  });
  const first =
    "Opening.\n\n- Parent\n  - [x] Kept dispatch://CORE/artifact/runbook-md\n  - Growing";
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown={first} preservePaintedNodes />
  );
  const body = markdownElement(view.container);
  const removed = nodesRemovedDuring(body);
  try {
    const link = await within(body).findByRole("link", { name: "Runbook.md" });
    const item = link.closest("li");
    const checkbox = item?.querySelector<HTMLInputElement>("input");
    const label = link.firstChild;
    const lead = within(body).getByText("Opening.");
    const words = lead.firstChild;
    expect(item).not.toBeNull();
    expect(label).not.toBeNull();
    expect(words).not.toBeNull();
    expect(checkbox).toBeInstanceOf(HTMLInputElement);

    const inserted = first.replace("\n\n- Parent", "\n\nNew paragraph.\n\n- Parent");
    view.rerender(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`${inserted} now\n  - Added after it`}
        preservePaintedNodes
      />
    );
    expect(await within(body).findByText("Growing now")).toBeInTheDocument();
    expect(within(body).getByText("Added after it")).toBeInTheDocument();
    const retained = within(body).getByRole("link", { name: "Runbook.md" });
    expect(retained).toBe(link);
    expect(retained).toHaveAttribute("href", "/projects/CORE/documents/runbook-md");
    expect(retained.firstChild).toBe(label);
    expect(retained.closest("li")).toBe(item);
    expect(item?.querySelectorAll("input")).toHaveLength(1);
    expect(item?.querySelector("input")).toBe(checkbox);
    expect(checkbox?.checked).toBe(true);
    expect(checkbox?.disabled).toBe(true);
    expect(within(body).getByText("Opening.")).toBe(lead);
    expect(lead.firstChild).toBe(words);
    const detached = removed();
    for (const node of [item, checkbox, link, label, lead, words]) {
      expect(detached).not.toContain(node);
    }
  } finally {
    removed();
    view.unmount();
    summary.mockRestore();
  }
});

test("preserves unchanged list items when an earlier list disappears and the kept list grows", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"- alpha\n- beta\n\nMiddle.\n\n- kept one\n- kept two"}
      preservePaintedNodes
    />
  );
  const body = markdownElement(view.container);
  const removed = nodesRemovedDuring(body);
  try {
    const one = await within(body).findByText("kept one");
    const two = within(body).getByText("kept two");
    const list = one.closest("ul");
    const oneText = one.firstChild;
    const twoText = two.firstChild;

    view.rerender(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={"Middle.\n\n- kept one\n- kept two\n- added"}
        preservePaintedNodes
      />
    );
    expect(await within(body).findByText("added")).toBeInTheDocument();
    expect(body.querySelector("ul")).toBe(list);
    const items = topItems(view.container);
    expect(items.map((item) => item.textContent)).toEqual(["kept one", "kept two", "added"]);
    expect(items[0]).toBe(one);
    expect(items[1]).toBe(two);
    expect(one.firstChild).toBe(oneText);
    expect(two.firstChild).toBe(twoText);
    const touched = removed();
    for (const node of [list, one, two, oneText, twoText]) expect(touched).not.toContain(node);
  } finally {
    removed();
    view.unmount();
  }
});

test("preserves unchanged list items shared by many candidate lists", async () => {
  const first = [
    "- unrelated",
    ...Array.from({ length: 9 }, (_, index) => `- kept\n- old label ${index + 1}`),
  ].join("\n\nBetween lists.\n\n");
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown={first} preservePaintedNodes />
  );
  const body = markdownElement(view.container);
  try {
    await within(body).findByText("old label 9");
    const original = new Map(
      within(body)
        .getAllByText("kept")
        .map((item) => [item, item.firstChild])
    );
    expect(original.size).toBe(9);

    view.rerender(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={"- kept\n- added"} preservePaintedNodes />
    );
    expect(await within(body).findByText("added")).toBeInTheDocument();
    const kept = within(body).getByText("kept");
    const text = original.get(kept);
    if (text === undefined) throw new Error("The repaint replaced the original list item.");
    expect(kept.firstChild).toBe(text);
  } finally {
    view.unmount();
  }
});

test("preserves unchanged items inside a growing quote when an earlier quote disappears", async () => {
  const view = render(
    <MarkdownBody
      taskComments={WHOLE_TEXT}
      markdown={"> - unrelated\n\nBetween quotes.\n\n> - kept"}
      preservePaintedNodes
    />
  );
  const body = markdownElement(view.container);
  try {
    const kept = await within(body).findByText("kept");
    const item = kept.closest("li");
    const list = kept.closest("ul");
    const quote = kept.closest("blockquote");
    const text = kept.firstChild;
    expect(quote).toBeInstanceOf(HTMLElement);

    view.rerender(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={"> - kept\n> - added"}
        preservePaintedNodes
      />
    );
    expect(await within(body).findByText("added")).toBeInTheDocument();
    expect(body.querySelector("blockquote")).toBe(quote);
    expect(body.querySelector("ul")).toBe(list);
    expect(body.querySelector("li")).toBe(item);
    expect(within(body).getByText("kept")).toBe(kept);
    expect(kept.firstChild).toBe(text);
  } finally {
    view.unmount();
  }
});

test("preserves unchanged paragraphs and their paint timing when siblings reorder", async () => {
  const firstPaint = "First paragraph.\n\nSecond paragraph.\n\nLast paragraph.";
  const view = render(
    <MarkdownBody taskComments={WHOLE_TEXT} markdown={firstPaint} preservePaintedNodes />
  );
  const body = markdownElement(view.container);
  const removed = nodesRemovedDuring(body);

  try {
    const first = await within(body).findByText("First paragraph.");
    const second = within(body).getByText("Second paragraph.");
    const last = within(body).getByText("Last paragraph.");
    first.setAttribute("elementtiming", "turn-paint");

    // The new paragraph could take the first paragraph's shell if the timing marker made it
    // compare as a changed node.
    const reordered = "Second paragraph.\n\nNew paragraph.\n\nFirst paragraph.\n\nLast paragraph.";
    view.rerender(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={reordered} preservePaintedNodes />
    );
    const added = await within(body).findByText("New paragraph.");
    const paragraphs = topParagraphs(view.container);
    expect(paragraphs[0]).toBe(second);
    expect(paragraphs[1]).toBe(added);
    expect(paragraphs[2]).toBe(first);
    expect(paragraphs[3]).toBe(last);
    expect(first).toHaveAttribute("elementtiming", "turn-paint");

    first.setAttribute("data-after-paint", "kept");
    view.rerender(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={reordered.replace("First paragraph.", "First paragraph grew.")}
        preservePaintedNodes
      />
    );
    expect(await within(body).findByText("First paragraph grew.")).toBe(first);
    expect(first).toHaveAttribute("elementtiming", "turn-paint");
    expect(first).toHaveAttribute("data-after-paint", "kept");
    expect(removed()).not.toContain(last);
  } finally {
    removed();
    view.unmount();
  }
});

/** The element a body is painted into (`markdownClassName`), which carries `data-markdown-pending`
 *  while the worker owes its formatting and `data-markdown-fallback` when the parser refused it. */
function markdownElement(container: HTMLElement): HTMLElement {
  return container.firstElementChild as HTMLElement;
}

/** Both marks are React state: the commit that clears `data-markdown-pending`, and the one that
 *  sets `data-markdown-fallback`, are queued when the painter's last piece is in, after the
 *  painter has written the body itself straight into the element. A row that waits on what the
 *  painter wrote - its items, its paragraphs, its text - is therefore through that wait before
 *  the commit lands, so a read of a mark the commit changes is waited for rather than read at
 *  once (sjawhar/legion#2519). */
function pendingMark(container: HTMLElement): string | null {
  return markdownElement(container).getAttribute("data-markdown-pending");
}

function fallbackMark(container: HTMLElement): string | null {
  return markdownElement(container).getAttribute("data-markdown-fallback");
}

/** The body's own list items, not an `ask` block's options, so a row counts what it wrote. */
function topItems(container: HTMLElement): HTMLElement[] {
  return Array.from(markdownElement(container).querySelectorAll<HTMLElement>(":scope > ul > li"));
}

/** A list longer than the threshold, under a lead line that is the row's own, so no row reads
 *  the answer the engine cached for another row's body. */
const longItems = Math.ceil(markdownWorkerThreshold / "- x\n".length) + 200;

function longBody(lead: string): string {
  return `${lead}\n\n${"- x\n".repeat(longItems)}`;
}

/** A body past the threshold written as plain paragraphs, with no list in it, so the rows below
 *  count what one task of a paint puts in without the body's finishing pass moving anything
 *  after it. */
const paragraphs = Math.ceil(markdownWorkerThreshold / "x\n\n".length) + 200;

function paragraphBody(lead: string): string {
  return `${lead}\n\n${"x\n\n".repeat(paragraphs)}`;
}

/** The body's own paragraphs, the lead one included. */
function topParagraphs(container: HTMLElement): HTMLElement[] {
  return Array.from(markdownElement(container).querySelectorAll<HTMLElement>(":scope > p"));
}

/** The text standing in the element beside its blocks: a body's own literal text, which a paint
 *  replaces rather than stands behind. */
function looseText(container: HTMLElement): string {
  return Array.from(markdownElement(container).childNodes)
    .filter((node) => node.nodeName === "#text")
    .map((node) => node.textContent ?? "")
    .join("");
}

/** The next task, so a row reads what one slice of a paint left in the element: the task that
 *  slice queued is ahead of this one, so exactly one of them has run when it resolves.
 *
 *  This one stays on the real clock (INFRA-1505). A paint fills one task until its budget runs
 *  out, and that budget is read from `performance.now()` (`paint-slices.ts`,
 *  `paintAcrossTasks`), which `jest.useFakeTimers()` freezes: under a fake clock one task
 *  paints the whole body, so the rows below - which read what a single slice left in the
 *  element - would have nothing to read. The rows also drive the parse worker through
 *  `parse-worker-fixture.ts`, whose own `tick` is a zero-delay `setTimeout` that a fake clock
 *  leaves waiting for an advance nothing makes. */
function nextTask(): Promise<void> {
  const { promise, resolve } = Promise.withResolvers<void>();
  setTimeout(resolve, 0);
  return promise;
}

/** Every count of the body's own paragraphs the element passes through from the call on, in
 *  order and from its own changes rather than from what a task happens to leave; the call it
 *  answers with ends the watch and gives them. */
function paragraphCounts(element: HTMLElement): () => number[] {
  const counts: number[] = [];
  let count = element.querySelectorAll(":scope > p").length;
  const take = (records: MutationRecord[]): void => {
    for (const record of records) {
      for (const node of Array.from(record.removedNodes)) {
        count -= node.nodeName === "P" ? 1 : 0;
      }
      for (const node of Array.from(record.addedNodes)) {
        count += node.nodeName === "P" ? 1 : 0;
      }
      counts.push(count);
    }
  };
  const watch = new MutationObserver(take);
  watch.observe(element, { childList: true });
  return () => {
    take(watch.takeRecords());
    watch.disconnect();
    return counts;
  };
}

/** What the element held when the paint that replaced a part-built one took it over. That paint
 *  empties the element a node at a time before its first batch, so what it took is the top of
 *  the run of counts falling to nothing (`MarkdownBody`'s `replaceBlockInSlices`). */
function heldWhenEmptied(counts: readonly number[]): number {
  let at = counts.lastIndexOf(0);
  while (at > 0 && counts[at - 1] === counts[at] + 1) {
    at -= 1;
  }
  return counts[at];
}

/** Record detachments, including nodes put right back before the next task. */
function nodesRemovedDuring(element: HTMLElement): () => readonly Node[] {
  const removed: Node[] = [];
  const take = (records: readonly MutationRecord[]): void => {
    for (const { removedNodes } of records) removed.push(...removedNodes);
  };
  const watch = new MutationObserver(take);
  watch.observe(element, { childList: true, subtree: true });
  return () => {
    take(watch.takeRecords());
    watch.disconnect();
    return removed;
  };
}

/** Stop on the first observed batch, not on a polling interval that can miss the whole paint. */
async function firstRepaintBatch(container: HTMLElement, before: number): Promise<number> {
  let count = topParagraphs(container).length;
  for (let task = 0; task < 200 && count <= before; task += 1) {
    await act(nextTask);
    count = topParagraphs(container).length;
  }
  return count;
}

/**
 * A body longer than `markdownWorkerThreshold` is parsed in a Web Worker (sjawhar/legion#2519),
 * so the reader's own thread is free while the heaviest body on the page parses. These rows are
 * what a reader sees of that: the text at once, the formatting when the answer lands, their
 * place in the body kept across it, and - whatever becomes of the worker - a formatted body in
 * the end. `data-markdown-fallback` keeps its one meaning, a body the parser itself refused.
 */
describe("A long body parsed in the worker", () => {
  beforeEach(async () => {
    await warmMarkdownRenderer();
  });

  afterEach(restoreParseWorker);

  test("a pending body reads the extent of its literal markdown, not a different reference text", async () => {
    const worker = installFakeParseWorker();
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
    const markdown = `\ufeffCORE-1 cites CORE-1 ${"pending ".repeat(400)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} wholeText />);
    const element = markdownElement(view.container);
    try {
      await act(() => worker.waitForRequests(1));
      await waitFor(() => {
        expect(pendingMark(view.container)).toBe("true");
        expect(element.firstChild?.textContent).toBe("\ufeff");
        expect(element.querySelectorAll('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveLength(
          2
        );
      });
      expect(getIssueSummary).toHaveBeenCalledWith("CORE-1");
      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={markdown}
          referenceText={`Opening.\n\n${markdown}`}
          wholeText
        />
      );
      await waitFor(() => {
        expect(pendingMark(view.container)).toBe("true");
        expect(element.firstChild?.textContent).toBe("\ufeffCORE-1 cites ");
        expect(element.querySelectorAll('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveLength(
          1
        );
        expect(element.querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveAttribute(
          "href",
          "/issues/CORE-1"
        );
      });
      await act(() => worker.answer(0));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
      getIssueSummary.mockRestore();
    }
  });

  test("paints its text at once, marked pending, then its formatted body", async () => {
    const worker = installFakeParseWorker();
    const markdown = longBody("A list the worker is parsing");
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      // The reader has the body's own text while the worker parses it: readable, selectable,
      // and never the failure marker.
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(view.container.textContent).toBe(markdown);
      expect(fallbackMark(view.container)).toBeNull();
      expect(topItems(view.container)).toHaveLength(0);

      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      expect(view.container.textContent).not.toContain("- x");
    } finally {
      view.unmount();
    }
  });

  // The worker parses every body past the threshold, so the raw-HTML policy has to reach it as
  // the soft-break policy does: a retro's comment is longer than 2,000 characters far more often
  // than it is shorter, and it is the body the footer is on.
  test("renders the Markdown of a long body holding the Legion footer, with no comment in it", async () => {
    const worker = installFakeParseWorker();
    const markdown = `${longBody("A retro the worker is parsing")}\n${LEGION_FOOTER}\n`;
    expect(markdown.length).toBeGreaterThan(markdownWorkerThreshold);
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      expect(view.container.textContent).not.toContain("legion");
      expect(view.container.textContent).not.toContain("<!--");
    } finally {
      view.unmount();
    }
  });

  // The worker answers with the document as plain JSON, and the page builds a document of its own
  // schema from it. `Schema.nodeFromJSON` cannot: it checks each attribute against its type, and
  // the Markdown parser writes `title: null` for a picture with no title where the schema's
  // `image.title` is a string, so every body holding a picture would be refused. This row is what
  // fails if the page reaches for `nodeFromJSON` again.
  test("rebuilds a body holding a picture, which its own parser writes a null title for", async () => {
    const worker = installFakeParseWorker();
    // This row's page is at `about:blank`, where the picture's bytes cannot load: it falls back
    // to its reference, which resolves against CORE-1's summary, answered here as the rows above
    // answer it.
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([picture])
    );
    const markdown = longBody(
      "A picture over a list\n\n![shot.png](dispatch://CORE-1/artifact/shot-png@v1)"
    );
    const view = render(
      withQueries(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />)
    );

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      const shot = view.container.querySelector("[data-dispatch-picture]");
      expect(shot?.getAttribute("data-dispatch-picture")).toBe(
        "dispatch://CORE-1/artifact/shot-png@v1"
      );
      expect(shot?.getAttribute("data-picture-caption")).toBe("shot.png");
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  // A body wholly above the top of the page that fills while the reader reads below it is put
  // back for by how far the content under it moved, not by how far its own foot moved. The
  // bottom margin of a body's last block collapses through the element's foot, so the first
  // batch moves that foot against the content under it: here 18px, while the browser's own
  // scroll anchoring has held the content under it where it was, so the page must not move.
  test("puts the reader back by what the content under a body above them moved, not by its own foot", async () => {
    const worker = installFakeParseWorker();
    const box = (top: number, bottom: number) =>
      ({
        bottom,
        height: bottom - top,
        left: 0,
        right: 600,
        top,
        width: 600,
        x: 0,
        y: top,
      }) as DOMRect;
    const rects = spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (
      this: Element
    ) {
      if (this.classList.contains("dispatch-markdown")) {
        return box(-900, this.querySelector("p") === null ? -800 : -782);
      }
      return this.getAttribute("data-testid") === "under" ? box(-790, -770) : box(0, 0);
    });
    const scrollBy = spyOn(window, "scrollBy").mockImplementation(() => undefined);
    const view = render(
      <>
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={paragraphBody("A long body above the reader")}
        />
        <p data-testid="under">The turn the reader is reading.</p>
      </>
    );

    try {
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(scrollBy).not.toHaveBeenCalled();
    } finally {
      rects.mockRestore();
      scrollBy.mockRestore();
      view.unmount();
    }
  });

  // The live view hands each streamed delta to the same body as a longer `markdown`. Between the
  // delta and the worker's answer the reader keeps the paint they were reading: a turn that
  // flipped back to its source text on every delta would be unreadable while it streamed.
  test("keeps the formatted body it painted when its text grows, until the new answer lands", async () => {
    const worker = installFakeParseWorker();
    const first = longBody("A turn still streaming");
    const grown = `${first}${"- y\n".repeat(50)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={grown} />);
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(topItems(view.container)).toHaveLength(longItems);
      expect(view.container.textContent).not.toContain("- x");
      expect(fallbackMark(view.container)).toBeNull();

      await act(() => worker.answer(1));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems + 50));
      expect(topItems(view.container).at(-1)?.textContent).toBe("y");
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  // A turn streaming into the live view hands the same body a longer source every frame. The
  // frame the worker has already started on cannot be taken back, so the page waits for that one
  // answer and posts the frame the reader is waiting for in its place, rather than one message
  // per frame: the worker is made to parse exactly one stale frame. That frame is the newest
  // parse the reader can be given until the stream pauses, so it is painted when it lands, and
  // the element stays marked pending because the frame they are on is still owed. A queue that
  // posted each frame as it arrived would have the worker parse every one of them
  // (sjawhar/legion#2519).
  test("gives the worker one stale frame while a turn streams, and paints it while the newest is owed", async () => {
    const worker = installFakeParseWorker();
    const first = longBody("A turn streaming past the worker");
    const grown = `${first}${"- y\n".repeat(50)}`;
    const grownAgain = `${grown}${"- z\n".repeat(50)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      await worker.waitForRequests(1);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={grown} />);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={grownAgain} />);
      await flushTasks();
      // The worker holds the frame it started on and nothing else: neither frame written since
      // was posted behind it.
      expect(worker.requests.map(({ markdown }) => markdown)).toEqual([first]);

      // The stale frame's answer lands. It is what the reader is shown, and the frame they are
      // on takes its place in the worker.
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      expect(pendingMark(view.container)).toBe("true");
      expect(fallbackMark(view.container)).toBeNull();
      expect(worker.requests.map(({ markdown }) => markdown)).toEqual([first, grownAgain]);

      await act(() => worker.answer(1));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems + 100));
      expect(topItems(view.container).at(-1)?.textContent).toBe("z");
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  // What a reader watching a long turn sees. The live view renders up to ten frames a second
  // (`AgentThread.tsx`), and a parse of a long body takes longer than the gap between two of
  // them, so every frame cancels the parse of the frame before it. An element that took only
  // the answer to the frame it is on would be shown nothing for as long as the stream ran: each
  // answer would land for a frame already replaced. The answer to a frame this element asked
  // for is painted instead, however many frames have been written since, so the body grows one
  // parse behind the stream (sjawhar/legion#2519).
  test("grows through a stream whose frames outrun the worker, a parse behind it", async () => {
    const worker = installFakeParseWorker();
    const frames = [0, 1, 2, 3, 4].map(
      (frame) => `${longBody("A turn the worker cannot keep up with")}${"- y\n".repeat(frame * 20)}`
    );
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[0]} />);

    try {
      await worker.waitForRequests(1);
      // Two more frames are written while the worker is still on the first: the reader is shown
      // the frame it was holding, and the newest takes its place.
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[1]} />);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[2]} />);
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      expect(pendingMark(view.container)).toBe("true");

      // The stream writes on while that frame is parsed, and the body grows again.
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[3]} />);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[4]} />);
      await act(() => worker.answer(1));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems + 40));
      expect(pendingMark(view.container)).toBe("true");

      // The stream stops. The frame the reader is on is the one the worker is holding, and the
      // body ends on it, marked neither pending nor as the fallback.
      await act(() => worker.answer(2));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems + 80));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("slices the paint of a changed source into a body it already shows formatted", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A long comment before its edit");
    const edited = `${first}${"y\n\n".repeat(50)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} />);
      await act(() => worker.answer(1));
      // The answer puts in at most one batch before handing back the thread.
      expect(topParagraphs(view.container).length).toBeLessThan(paragraphs + 51);

      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 51));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("retains painted blocks while slicing the paint of a changed source", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A long turn before it grows");
    const added = 750;
    const edited = `${first}${"y\n\n".repeat(added)}`;
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={first} preservePaintedNodes />
    );
    const removed = nodesRemovedDuring(markdownElement(view.container));

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));
      const original = topParagraphs(view.container);

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} preservePaintedNodes />
      );
      await act(() => worker.answer(1));
      expect(topParagraphs(view.container).length).toBeLessThan(original.length + added);

      const count = await firstRepaintBatch(view.container, original.length);
      expect(count).toBeGreaterThan(original.length);
      expect(count).toBeLessThan(original.length + added);
      expect(pendingMark(view.container)).toBe("true");
      await waitFor(() =>
        expect(topParagraphs(view.container)).toHaveLength(original.length + added)
      );
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      const after = topParagraphs(view.container);
      const touched = new Set(removed());
      for (const [index, node] of original.entries()) {
        expect(after[index]).toBe(node);
        expect(touched.has(node)).toBe(false);
      }
    } finally {
      removed();
      view.unmount();
    }
  });

  test("goes on filling a body when the next frame arrives mid-paint, rather than leaving part of one", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A long comment the reader is watching");
    const edited = `${first}${"y\n\n".repeat(50)}`;
    const editedAgain = `${edited}${"z\n\n".repeat(50)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} />);
      await act(() => worker.answer(1));
      // The edit has emptied the element and is filling it a batch at a time.
      await waitFor(() =>
        expect(topParagraphs(view.container).length).toBeLessThan(paragraphs + 1)
      );

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={editedAgain} />);
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 51));
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(fallbackMark(view.container)).toBeNull();

      await act(() => worker.answer(2));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 101));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("keeps painted paragraphs when the next frame arrives mid-paint", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A long turn the reader is watching");
    const added = 750;
    const edited = `${first}${"y\n\n".repeat(added)}`;
    const editedAgain = `${edited}${"z\n\n".repeat(50)}`;
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={first} preservePaintedNodes />
    );

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));
      const lead = topParagraphs(view.container)[0];

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} preservePaintedNodes />
      );
      await act(() => worker.answer(1));
      const count = await firstRepaintBatch(view.container, paragraphs + 1);
      expect(count).toBeGreaterThan(paragraphs + 1);
      expect(count).toBeLessThan(paragraphs + 1 + added);
      expect(pendingMark(view.container)).toBe("true");
      expect(topParagraphs(view.container)[0]).toBe(lead);

      // The next frame lands mid-paint. The body being painted still arrives whole, and the
      // element stays marked pending, since that frame is owed.
      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={editedAgain} preservePaintedNodes />
      );
      await waitFor(() =>
        expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1 + added)
      );
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(fallbackMark(view.container)).toBeNull();
      expect(topParagraphs(view.container).at(-1)?.textContent).toBe("y");
      expect(topParagraphs(view.container)[0]).toBe(lead);

      await act(() => worker.answer(2));
      await waitFor(() =>
        expect(topParagraphs(view.container)).toHaveLength(paragraphs + 51 + added)
      );
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      expect(topParagraphs(view.container).at(-1)?.textContent).toBe("z");
      expect(topParagraphs(view.container)[0]).toBe(lead);
    } finally {
      view.unmount();
    }
  });

  // The same frame mid-paint, on an element that had nothing painted in it when the paint
  // began: a reader opening the live session view while a long turn streams gets a pending
  // first render and a frame every 100 ms, so the first frame lands while the first paint is
  // still filling the element. A paint is stopped by nothing but the paint that replaces it, so
  // the element must be left to it: the new frame's own text written here would stand in front
  // of the batches still arriving behind it, and that is what the reader would read until that
  // frame's answer and its whole paint landed (sjawhar/legion#2519).
  test("writes no text beside a paint filling a freshly mounted element when a frame arrives", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A turn a reader opened while it streamed");
    const grown = `${first}${"y\n\n".repeat(50)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      // Nothing is painted here and nothing is painting: the reader has the body's own text,
      // which is what a first render owes them.
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(looseText(view.container)).toBe(first);
      expect(topParagraphs(view.container)).toHaveLength(0);

      await act(() => worker.answer(0));
      // One task at a time up to the first batch, which is where the paint replaces that text.
      for (let task = 0; task < 50 && topParagraphs(view.container).length === 0; task += 1) {
        await act(nextTask);
      }
      const landed = topParagraphs(view.container).length;
      expect(landed).toBeGreaterThan(0);
      expect(landed).toBeLessThan(paragraphs + 1);

      // The frame arrives in the middle of that paint.
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={grown} />);
      // No text of that frame stands beside the blocks still arriving: about 2,800 characters
      // of it would otherwise read in front of them, so the count is what this asserts.
      expect(looseText(view.container).length).toBe(0);
      expect(topParagraphs(view.container).length).toBeGreaterThanOrEqual(landed);

      // The paint still puts its whole body in, with no text of the new frame beside it, and
      // the element stays pending because that frame is owed.
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));
      expect(looseText(view.container).length).toBe(0);
      expect(pendingMark(view.container)).toBe("true");
      expect(fallbackMark(view.container)).toBeNull();

      await act(() => worker.answer(1));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 51));
      expect(looseText(view.container).length).toBe(0);
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  function storedFrame(lines: readonly string[], onRendered: () => void): ReactNode {
    return (
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={lines.join("\n\n")}
        onRendered={onRendered}
        preservePaintedNodes
        tree={{
          type: "doc",
          content: lines.map((text) => ({ type: "paragraph", content: [{ type: "text", text }] })),
        }}
      />
    );
  }

  test("preserves unchanged blocks from multiple visible batches while the first paint is pending", () => {
    const original = Array.from({ length: 760 }, (_, index) => `Paragraph ${index + 1}.`);
    const latest = [...original, "The newest paragraph."];
    let completed = 0;
    const onRendered = (): void => {
      completed += 1;
    };
    const frame = (lines: readonly string[]): ReactNode => storedFrame(lines, onRendered);
    const clock = stepPageTasks();
    const view = render(frame(original));
    const removed = nodesRemovedDuring(markdownElement(view.container));
    try {
      // 251 paragraphs and their text nodes exceed one 500-node batch.
      clock.stepUntil(() => topParagraphs(view.container).length > 250);
      const attached = topParagraphs(view.container);
      const words = attached.map((item) => item.firstChild);
      expect(attached.length).toBeLessThan(original.length);
      expect(pendingMark(view.container)).toBe("true");
      expect(completed).toBe(0);

      view.rerender(frame([...original, "A superseded answer."]));
      view.rerender(frame(latest));
      expect(pendingMark(view.container)).toBe("true");
      expect(topParagraphs(view.container)[0]).toBe(attached[0]);
      clock.stepUntil(() => pendingMark(view.container) === null);

      expect(completed).toBe(2);
      const after = topParagraphs(view.container);
      expect(after.map((item) => item.textContent)).toEqual(latest);
      expect(looseText(view.container)).toBe("");
      const detached = new Set(removed());
      for (const [index, item] of attached.entries()) {
        const text = words[index];
        expect(after[index]).toBe(item);
        expect(item.firstChild).toBe(text);
        expect(detached.has(item)).toBe(false);
        if (text != null) expect(detached.has(text)).toBe(false);
      }

      const stillPainting = [...latest, ...original];
      view.rerender(frame(stillPainting));
      clock.stepUntil(() => topParagraphs(view.container).length > latest.length);
      view.rerender(frame([...stillPainting, "This paint must not run."]));
      view.unmount();
      clock.stepUntil(() => clock.pending() === 0);
      expect(completed).toBe(2);
    } finally {
      removed();
      view.unmount();
      clock.restore();
    }
  });

  test("paints the next ready frame after a sliced paint throws during reconciliation", () => {
    const original = Array.from({ length: 760 }, (_, index) => `Paragraph ${index + 1}.`);
    const latest = [...original, "The next ready frame."];
    const failure = new Error("Reconciliation failed");
    let completed = 0;
    const onRendered = (): void => {
      completed += 1;
    };
    const clock = stepPageTasks();
    const view = render(storedFrame(original, onRendered));
    const element = markdownElement(view.container);
    try {
      clock.stepUntil(() => topParagraphs(view.container).length > 250);
      expect(topParagraphs(view.container).length).toBeLessThan(original.length);
      expect(pendingMark(view.container)).toBe("true");

      const insert = spyOn(element, "insertBefore").mockImplementationOnce(() => {
        throw failure;
      });
      try {
        view.rerender(storedFrame([...original, "The older ready frame."], onRendered));
        view.rerender(storedFrame(latest, onRendered));
        expect(clock.stepUntilError()).toBe(failure);
      } finally {
        insert.mockRestore();
      }

      clock.stepUntil(() => pendingMark(view.container) === null);
      expect(topParagraphs(view.container).map((item) => item.textContent)).toEqual(latest);
      expect(completed).toBe(1);
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
      clock.restore();
    }
  });

  test("keeps the completed body when a sliced paint throws in a completion hook", () => {
    const original = Array.from({ length: 760 }, (_, index) => `Paragraph ${index + 1}.`);
    const latest = [...original, "The next ready frame."];
    const failure = new Error("The completion hook failed");
    const onRendered = (): never => {
      throw failure;
    };
    const clock = stepPageTasks();
    const view = render(storedFrame(original, onRendered));
    try {
      clock.stepUntil(() => topParagraphs(view.container).length > 250);
      const attached = topParagraphs(view.container);
      expect(attached.length).toBeLessThan(original.length);
      expect(pendingMark(view.container)).toBe("true");

      expect(clock.stepUntilError()).toBe(failure);
      expect(topParagraphs(view.container).map((item) => item.textContent)).toEqual(original);
      expect(topParagraphs(view.container)[0]).toBe(attached[0]);
      expect(pendingMark(view.container)).toBeNull();
      expect(fallbackMark(view.container)).toBeNull();

      let completed = 0;
      view.rerender(
        storedFrame(latest, () => {
          completed += 1;
        })
      );
      clock.stepUntil(() => pendingMark(view.container) === null);
      const after = topParagraphs(view.container);
      expect(after.map((item) => item.textContent)).toEqual(latest);
      expect(after[0]).toBe(attached[0]);
      expect(completed).toBe(1);
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
      clock.restore();
    }
  });

  test("links the source and unmounts old portals when the final sliced paint throws", () => {
    const summary = spyOn(api, "getProjectDocumentSummary").mockResolvedValue({
      id: "artifact-1",
      kind: "doc",
      latest_version: 4,
      name: "Runbook.md",
      project: "CORE",
      slug: "runbook-md",
    });
    const original = ["See dispatch://CORE/artifact/runbook-md"];
    const added = Array.from({ length: 760 }, (_, index) => `Paragraph ${index + 1}.`);
    const final = [...original, ...added];
    const failure = new Error("The final reconciliation failed");
    let completed = 0;
    const onRendered = (): void => {
      completed += 1;
    };
    const clock = stepPageTasks();
    const view = render(storedFrame(original, onRendered));
    const element = markdownElement(view.container);
    try {
      const outlet = within(element).getByRole("link");
      expect(outlet.firstChild).not.toBeNull();
      view.rerender(storedFrame(final, onRendered));
      clock.stepUntil(() => topParagraphs(view.container).length > original.length);
      expect(topParagraphs(view.container).length).toBeLessThan(final.length);
      expect(pendingMark(view.container)).toBe("true");

      const insert = spyOn(element, "insertBefore").mockImplementationOnce(() => {
        throw failure;
      });
      try {
        expect(clock.stepUntilError()).toBe(failure);
      } finally {
        insert.mockRestore();
      }

      expect(looseText(view.container)).toBe(`See \n\n${added.join("\n\n")}`);
      expect(element.childElementCount).toBe(1);
      const link = within(element).getByRole("link");
      expect(link).toHaveAttribute("href", "/projects/CORE/documents/runbook-md");
      expect(link.firstChild).not.toBeNull();
      expect(element.contains(outlet)).toBe(false);
      expect(outlet.firstChild).toBeNull();
      expect(fallbackMark(view.container)).toBe("true");
      expect(pendingMark(view.container)).toBeNull();
      expect(clock.pending()).toBe(0);
      expect(completed).toBe(1);
    } finally {
      view.unmount();
      clock.restore();
      summary.mockRestore();
    }
  });

  for (const wholeText of [true, false]) {
    test(`a failed reconciliation of a ${wholeText ? "whole text links a key past its byte order mark" : "piece keeps a key right after its byte order mark as text and links a later one"}`, async () => {
      const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
      const view = render(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="See CORE-1." preservePaintedNodes />
      );
      try {
        await within(markdownElement(view.container)).findByRole("link", {
          name: "CORE-1, In progress, Core one",
        });
        const lines = [
          wholeText ? "\ufeffCORE-1 failed." : "\ufeffCORE-1 cites CORE-1 after failure.",
          ...Array.from({ length: 760 }, (_, index) => `Paragraph ${index + 1}.`),
        ];
        const markdown = lines.join("\n\n");
        const clock = stepPageTasks();
        try {
          view.rerender(
            <MarkdownBody
              taskComments={WHOLE_TEXT}
              markdown={markdown}
              preservePaintedNodes
              tree={{
                type: "doc",
                content: lines.map((text) => ({
                  type: "paragraph",
                  content: [{ type: "text", text }],
                })),
              }}
              wholeText={wholeText}
            />
          );
          clock.stepUntil(() => topParagraphs(view.container).length > 250);
          expect(topParagraphs(view.container).length).toBeLessThan(lines.length);
          const element = markdownElement(view.container);
          const failure = new Error("The byte order mark frame could not reconcile");
          const insert = spyOn(element, "insertBefore").mockImplementationOnce(() => {
            throw failure;
          });
          try {
            expect(clock.stepUntilError()).toBe(failure);
          } finally {
            insert.mockRestore();
          }
          expect(fallbackMark(view.container)).toBe("true");
          expect(pendingMark(view.container)).toBeNull();
          expect(element.textContent?.startsWith("\ufeff")).toBe(true);
          expect(element.querySelector('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveAttribute(
            "href",
            "/issues/CORE-1"
          );
          expect(element.querySelectorAll('a[data-dispatch-ref="dispatch://CORE-1"]')).toHaveLength(
            1
          );
          expect(element.firstChild?.textContent).toBe(
            wholeText ? "\ufeff" : "\ufeffCORE-1 cites "
          );
          expect(topParagraphs(view.container)).toHaveLength(0);
          expect(clock.pending()).toBe(0);
        } finally {
          clock.restore();
        }
      } finally {
        view.unmount();
        getIssueSummary.mockRestore();
      }
    });
  }

  test("shows the failed frame's source while a newer worker frame is owed", async () => {
    const worker = installFakeParseWorker();
    const original = Array.from({ length: 760 }, (_, index) => `Paragraph ${index + 1}.`);
    const source = original.join("\n\n");
    const latest = `${source}\n\n**The new worker frame.**`;
    const failure = new Error("Reconciliation failed while a worker frame was owed");
    let completed = 0;
    const onRendered = (): void => {
      completed += 1;
    };
    const clock = stepPageTasks();
    const view = render(storedFrame(original, onRendered));
    const element = markdownElement(view.container);
    try {
      try {
        clock.stepUntil(() => topParagraphs(view.container).length > 0);
        view.rerender(
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={latest}
            onRendered={onRendered}
            preservePaintedNodes
          />
        );
        clock.stepUntil(() => worker.requests.length === 1);
        expect(worker.requests[0]?.markdown).toBe(latest);
        expect(topParagraphs(view.container).length).toBeLessThan(original.length);

        const insert = spyOn(element, "insertBefore").mockImplementationOnce(() => {
          throw failure;
        });
        try {
          expect(clock.stepUntilError()).toBe(failure);
        } finally {
          insert.mockRestore();
        }

        expect(looseText(view.container)).toBe(source);
        expect(topParagraphs(view.container)).toHaveLength(0);
        expect(pendingMark(view.container)).toBe("true");
        expect(fallbackMark(view.container)).toBeNull();
        expect(completed).toBe(0);
      } finally {
        // The fake worker delivers its answer on a real timer.
        clock.restore();
      }

      await act(() => worker.answer(0));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(
        within(element).getByText("The new worker frame.", { selector: "strong" })
      ).toBeInTheDocument();
      expect(topParagraphs(view.container)).toHaveLength(original.length + 1);
      expect(looseText(view.container)).toBe("");
      expect(fallbackMark(view.container)).toBeNull();
      expect(completed).toBe(1);
    } finally {
      view.unmount();
    }
  });

  // A ready replacement cancels the running paint and restores the body that preceded it.
  // The next paint takes over that whole body, not the prefix the canceled paint had added.
  test("holds none or all of the body it was reading while a part-built paint is replaced", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A body a reader is reading");
    const edited = `${first}${"y\n\n".repeat(50)}`;
    const editedAgain = `${edited}${"z\n\n".repeat(50)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} />);
      await act(() => worker.answer(1));
      await waitFor(() =>
        expect(topParagraphs(view.container).length).toBeLessThan(paragraphs + 1)
      );

      const changes = paragraphCounts(markdownElement(view.container));
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={editedAgain} />);
      await act(() => worker.answer(2));

      // Each task leaves the whole prior body or a growing part of its replacement.
      const seen: number[] = [];
      for (let task = 0; task < 200; task += 1) {
        seen.push(topParagraphs(view.container).length);
        if (seen.at(-1) === paragraphs + 101) {
          break;
        }
        await act(nextTask);
      }
      expect(seen.at(-1)).toBe(paragraphs + 101);
      const filling = seen.findIndex((count) => count !== paragraphs + 1);
      expect(seen.slice(0, filling)).toEqual(seen.slice(0, filling).map(() => paragraphs + 1));
      expect(seen.slice(filling)).toEqual([...seen.slice(filling)].sort((a, b) => a - b));
      expect(new Set(seen.slice(filling)).size).toBe(seen.length - filling);
      expect(heldWhenEmptied(changes())).toBe(paragraphs + 1);
    } finally {
      view.unmount();
    }
  });

  test("preserves unchanged paragraphs while the previous paint finishes", async () => {
    const worker = installFakeParseWorker();
    const lead = "A turn a reader is reading";
    const first = paragraphBody(lead);
    const reordered = `x\n\n${lead}\n\n${"x\n\n".repeat(paragraphs - 1)}`;
    const added = 900;
    const edited = `${reordered}${"y\n\n".repeat(added)}`;
    const editedAgain = `${first}${"z\n\n".repeat(50)}`;
    let completed = 0;
    const onRendered = (): void => {
      completed += 1;
    };
    const view = render(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={first}
        onRendered={onRendered}
        preservePaintedNodes
      />
    );
    const removed = nodesRemovedDuring(markdownElement(view.container));

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      const original = topParagraphs(view.container);
      expect(original).toHaveLength(paragraphs + 1);
      expect(completed).toBe(1);

      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={edited}
          onRendered={onRendered}
          preservePaintedNodes
        />
      );
      await act(() => worker.answer(1));
      const count = await firstRepaintBatch(view.container, original.length + 50);
      expect(count).toBeGreaterThan(original.length + 50);
      expect(count).toBeLessThan(original.length + added);
      expect(pendingMark(view.container)).toBe("true");
      expect(topParagraphs(view.container)[0]).toBe(original[1]);
      expect(topParagraphs(view.container)[1]).toBe(original[0]);
      const temporary = topParagraphs(view.container).slice(original.length);
      expect(temporary[0]?.textContent).toBe("y");

      view.rerender(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={editedAgain}
          onRendered={onRendered}
          preservePaintedNodes
        />
      );
      await act(() => worker.answer(2));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      expect(completed).toBe(3);
      const after = topParagraphs(view.container);
      expect(after).toHaveLength(original.length + 50);
      expect(after.slice(original.length).every((node) => node.textContent === "z")).toBe(true);
      const touched = new Set(removed());
      for (const [index, node] of original.entries()) {
        expect(after[index]).toBe(node);
        if (index > 1) expect(touched.has(node)).toBe(false);
      }
      for (const node of temporary) {
        if (node.isConnected) expect(node.textContent).toBe("z");
        else expect(touched.has(node)).toBe(true);
      }
      expect(after).not.toContain(temporary.at(-1));
    } finally {
      removed();
      view.unmount();
    }
  });

  // A body the engine already has the answer for is rendered in the commit that mounts it, never
  // pending on the worker - and is still built across tasks, so between them the element holds
  // part of a body. It carries the marker all the same, which is what a reader's surface, and
  // every browser row that waits for a body to settle, reads to know the body is not all there.
  test("marks a body painted in slices from the answer cache as pending until its last piece", async () => {
    const worker = installFakeParseWorker();
    const markdown = paragraphBody("A body the engine has already parsed");
    const first = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    await act(() => worker.answer(0));
    await waitFor(() => expect(topParagraphs(first.container)).toHaveLength(paragraphs + 1));
    first.unmount();

    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    try {
      // The answer came from the cache: the worker was asked for this body once, on the mount
      // before.
      expect(worker.requests).toHaveLength(1);
      expect(topParagraphs(view.container).length).toBeLessThan(paragraphs + 1);
      expect(pendingMark(view.container)).toBe("true");

      await waitFor(() => expect(topParagraphs(view.container)).toHaveLength(paragraphs + 1));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  // The body's finishing pass (`finishBlock`) runs on the sliced path as it does on the
  // whole-body one: a task item draws its checkbox, ticked as its source is, and a tight item's
  // paragraph is unwrapped so the item reads as one line.
  test("draws its task checkboxes and unwraps its tight items when it is painted in slices", async () => {
    const worker = installFakeParseWorker();
    const pairs = Math.ceil(markdownWorkerThreshold / "- [ ] todo\n- [x] done\n".length) + 50;
    const markdown = `A long task list\n\n${"- [ ] todo\n- [x] done\n".repeat(pairs)}`;
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(pairs * 2));

      const items = topItems(view.container);
      const boxes = items.map((item) => item.querySelector<HTMLInputElement>("input"));
      expect(boxes.every((box) => box?.type === "checkbox" && box.disabled)).toBe(true);
      expect(boxes.map((box) => box?.checked)).toEqual(
        Array.from({ length: pairs * 2 }, (_unused, at) => at % 2 === 1)
      );
      // Each item is tight, so none of them keeps a paragraph of its own.
      expect(items.some((item) => item.querySelector("p") !== null)).toBe(false);
    } finally {
      view.unmount();
    }
  });

  // The parser refusing a body is the one final failure, and the only thing
  // `data-markdown-fallback` says: pending before it was interim, never a failure.
  test("ends as its literal text, marked as the fallback, where the parser refuses it", async () => {
    const worker = installFakeParseWorker();
    const refused =
      'A body with <span data-dispatch="bogus">a span</span> this schema has no node for';
    const markdown = longBody(refused);
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(fallbackMark(view.container)).toBeNull();

      await act(() => worker.answer(0));
      await waitFor(() => expect(fallbackMark(view.container)).toBe("true"));
      expect(pendingMark(view.container)).toBeNull();
      expect(view.container.textContent).toBe(markdown);
      expect(topItems(view.container)).toHaveLength(0);
    } finally {
      view.unmount();
    }
  });

  test("ends formatted on the page's own thread when no worker can be created", async () => {
    const worker = installFakeParseWorker({ refuseToCreate: true });
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={longBody("A page that allows no worker")} />
    );

    try {
      // The page parses it itself: the reader waits, and then reads the body as a list. A
      // worker that cannot be created is never the parser refusing the body.
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      expect(worker.created).toBeGreaterThan(0);
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("ends formatted on the page's own thread when the worker crashes", async () => {
    const worker = installFakeParseWorker();
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={longBody("A worker that crashes")} />
    );

    try {
      await act(() => worker.crash(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  // Nothing ever answers this body. The engine's deadline ends with the body parsed on the page;
  // this row shortens it through `setParseDeadline`, the seam `resetMermaidDiagrams` is for the
  // diagram renderer's own limit, so it proves what the deadline ends in without waiting out the
  // page's own 10 s: nothing in the row runs out on the real clock but that 50 ms. What the wait
  // below then waits for is the long body's own parse on the page's thread, which is work rather
  // than a timer, so it waits as every wait of this suite does: inside the budget `setup.ts`
  // gives it from the row's deadline.
  test("ends formatted on the page's own thread when the worker misses its deadline", async () => {
    const worker = installFakeParseWorker();
    setParseDeadline(50);
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={longBody("A worker that never answers")} />
    );

    try {
      await worker.waitForRequests(1);
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems), {
        interval: 250,
      });
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      setParseDeadline();
      view.unmount();
    }
  });

  // The other end of the same deadline. An element keeps its place on the parse the worker is
  // holding when it goes (`keepIfPosted`), which is how a streaming turn is shown the frame the
  // worker was on; what that place must not buy is the body parsed on the reader's own thread
  // once the deadline fires, since the element it was for has gone and `useRenderedMarkdown`
  // throws such an answer away - the freeze a reader who navigated away would feel for a body
  // nobody is looking at (sjawhar/legion#2519). A parse on the page would have cached its
  // answer, so the mount below would need no worker at all; it asks for one, which is what says
  // the page parsed nothing.
  test("parses nothing on the page when the deadline passes for a body its reader left", async () => {
    const worker = installFakeParseWorker();
    setParseDeadline(50);
    const markdown = longBody("A body left with the worker");
    const left = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    try {
      await worker.waitForRequests(1);
    } finally {
      left.unmount();
    }
    // The deadline fires with the element gone and its place still on the job, and stopping the
    // worker it was holding is what it does: that, rather than a wait of the test's, is what
    // says it has passed.
    await waitFor(() => expect(worker.workers[0]?.terminated).toBe(true));

    const back = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    try {
      await worker.waitForRequests(2);
      expect(worker.requests[1]?.markdown).toBe(markdown);
      expect(worker.workers).toHaveLength(2);
      expect(pendingMark(back.container)).toBe("true");

      await act(() => worker.answer(1));
      await waitFor(() => expect(topItems(back.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(back.container)).toBeNull());
      expect(fallbackMark(back.container)).toBeNull();
    } finally {
      setParseDeadline();
      back.unmount();
    }
  });

  // Every paint recomputes the ask hosts, so a body whose decision card arrives late draws it
  // from the answer it already has: the card is a dependency of the render, never a new parse.
  test("repaints for a new decision card without sending the body a second time", async () => {
    const worker = installFakeParseWorker();
    const markdown = `:::ask{urgency="high"}\n${askBody}\n${longBody("A decision above a list")}`;
    const view = render(
      <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
        <TextAskCard.Provider value={undefined}>
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />
        </TextAskCard.Provider>
      </MemoryRouter>
    );

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      const shell = await findAskShell(view.container);
      expect(within(shell).queryByText("Decision")).not.toBeInTheDocument();
      expect(worker.requests).toHaveLength(1);

      view.rerender(withAskCard(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />));
      const carded = await findAskShell(view.container);
      expect(await within(carded).findByText("Decision")).toBeDefined();
      await flushTasks();

      expect(worker.requests).toHaveLength(1);
      expect(topItems(view.container)).toHaveLength(longItems);
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  // One body on two surfaces is one request with two waiters (the Conversation's card and the
  // hover card of a reference to it both draw the same comment). A surface that goes away takes
  // its own waiter and nothing else: the body stays with the worker, and the answer reaches the
  // surface the reader is still looking at.
  test("answers the surface still mounted when another drops the same body first", async () => {
    const worker = installFakeParseWorker();
    const markdown = longBody("A body two surfaces draw");
    const leaving = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    const staying = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      await waitFor(() => expect(pendingMark(staying.container)).toBe("true"));
      await worker.waitForRequests(1);
      expect(worker.requests).toHaveLength(1);

      leaving.unmount();
      await flushTasks();
      expect(worker.requests).toHaveLength(1);

      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(staying.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(staying.container)).toBeNull());
      expect(fallbackMark(staying.container)).toBeNull();
    } finally {
      staying.unmount();
    }
  });

  // A surface that starts drawing a body the worker has already answered - the hover card of a
  // reference the reader points at after the card below it formatted - reads the answer the
  // engine kept, so it is formatted from its first paint and the worker hears nothing.
  test("paints a body whose answer already landed, without asking the worker again", async () => {
    const worker = installFakeParseWorker();
    const markdown = longBody("A body answered before the second surface drew it");
    const first = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);

    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(first.container)).toHaveLength(longItems));
    } finally {
      first.unmount();
    }
    await flushTasks();

    const later = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    try {
      await waitFor(() => expect(topItems(later.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(later.container)).toBeNull());
      expect(fallbackMark(later.container)).toBeNull();
      await flushTasks();
      expect(worker.requests).toHaveLength(1);
    } finally {
      later.unmount();
    }
  });
});

/**
 * The task form's comment (`task-comments.ts`): a stored text's tree holds `<!-- -->` alone in a
 * task's first paragraph where the task's content is a block, and the body draws that comment as
 * nothing while the tree keeps it. Each row draws a tree pmdoc's generator recorded for one of
 * its files (`task-form-drawing-fixture.ts`) beside its reference, the same tree with only that
 * comment taken out of its JSON; the two drawings must be the same markup, and the tree handed
 * over must read as it did before.
 */
describe("the task form's comment", () => {
  /** A body of `tree` as `MarkdownBody` draws it once its paint has landed: its markup, its text,
   *  and whether the tree reads as it did before. */
  async function drawnBody(
    tree: DisplayTree,
    {
      preservePaintedNodes,
      taskComments = WHOLE_TEXT,
      variant,
    }: {
      preservePaintedNodes?: boolean;
      taskComments?: TaskCommentScope;
      variant?: "block" | "inline";
    } = {}
  ): Promise<{ html: string; kept: boolean; text: string }> {
    const before = structuredClone(tree);
    const view = render(
      <MarkdownBody
        markdown=""
        preservePaintedNodes={preservePaintedNodes}
        taskComments={taskComments}
        tree={tree}
        variant={variant}
      />
    );
    try {
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      const element = markdownElement(view.container);
      return {
        html: element.innerHTML,
        kept: Bun.deepEquals(tree, before, true),
        text: element.textContent ?? "",
      };
    } finally {
      view.unmount();
    }
  }

  for (const variant of ["block", "inline"] as const) {
    for (const { hidden, name, shown, tree } of DRAWING_CASES) {
      test(`a ${variant} body of ${name} draws as the same tree with only the form's comment taken out, and keeps the tree`, async () => {
        const input = tree();
        const drawn = await drawnBody(input, { variant });
        const reference = await drawnBody(withoutFormComments(tree()), { variant });
        expect(drawn.html).toBe(reference.html);
        expect(drawn.kept, "the tree reads as it did before").toBe(true);
        expect(htmlValues(input), "the tree holds every comment").toHaveLength(
          hidden + shown.length
        );
        for (const value of shown) expect(drawn.text).toContain(value);
        if (hidden > 0) expect(drawn.text).not.toContain("<!--");
      });
    }
  }

  for (const { checked, name } of FORMS) {
    test(`a block body of ${name} draws the task's box ${checked ? "ticked" : "unticked"}, its empty first paragraph and the block after it`, async () => {
      const view = render(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown="" tree={formTree(name)} />
      );
      try {
        const item = await waitFor(() => {
          const found = view.container.querySelector<HTMLLIElement>('li[data-item-type="task"]');
          expect(found).not.toBeNull();
          return found as HTMLLIElement;
        });
        const [paragraph, block] = Array.from(item.children);
        expect(paragraph?.tagName).toBe("P");
        expect(Array.from(paragraph?.childNodes ?? [], (node) => node.nodeName)).toEqual(["INPUT"]);
        const box = paragraph?.firstChild as HTMLInputElement;
        expect(box.type).toBe("checkbox");
        expect(box.disabled).toBe(true);
        expect(box.checked).toBe(checked);
        expect(block?.tagName).toBe(name.endsWith("heading") ? "H1" : "BLOCKQUOTE");
        expect(block?.textContent).toContain("CHARLIE");
        expect(view.container.querySelector('[data-type="html"]')).toBeNull();
      } finally {
        view.unmount();
      }
    });
  }

  /** A tree of `copies` of the form's list, one after another: more nodes than one task puts
   *  into the page (`ATTACH_BATCH`), so the body is built and attached in slices. */
  function manyForms(name: string, copies: number): DisplayTree {
    const doc = formTree(name);
    const [list] = doc.content as DisplayTree[];
    return { ...doc, content: Array.from({ length: copies }, () => structuredClone(list)) };
  }

  for (const preservePaintedNodes of [false, true]) {
    for (const { checked, name } of FORMS.slice(0, 2)) {
      test(`a body of more than 500 nodes built in slices${preservePaintedNodes ? ", keeping painted nodes," : ""} draws every ${checked ? "ticked" : "unticked"} task of the form with its comment hidden`, async () => {
        const copies = 120;
        const input = manyForms(name, copies);
        const drawn = await drawnBody(input, { preservePaintedNodes });
        const reference = await drawnBody(withoutFormComments(manyForms(name, copies)), {
          preservePaintedNodes,
        });
        expect(drawn.html).toBe(reference.html);
        expect(drawn.kept, "the tree reads as it did before").toBe(true);
        expect(drawn.text).not.toContain("<!--");
        expect(drawn.html.split('type="checkbox"')).toHaveLength(copies + 1);
      });
    }
  }

  test("a body drawn with the empty cut draws the form's comment as it always has", async () => {
    const input = formTree("task-form-checked-heading");
    const drawn = await drawnBody(input, { taskComments: EMPTY_CUT });
    const whole = await drawnBody(formTree("task-form-checked-heading"));
    expect(drawn.text).toContain(COMMENT);
    expect(drawn.html).not.toBe(whole.html);
    expect(drawn.kept).toBe(true);
  });

  test("a cut hides exactly the comments it names, whatever the shape of the task around them", async () => {
    // The paragraph holding the comment alone, with no task around it, then the form's task: a
    // cut naming the first hides it and draws the task's comment, and one naming the second hides
    // that alone.
    const tree = (): DisplayTree => {
      const [paragraph] = formTree("inline-drawing-plain-paragraph").content as DisplayTree[];
      const form = formTree("task-form-checked-heading");
      return { ...form, content: [paragraph, ...(form.content as DisplayTree[])] };
    };
    const commentsShown = (html: string) => html.split('data-type="html"').length - 1;
    const first = await drawnBody(tree(), { taskComments: cutScope([0]) });
    const second = await drawnBody(tree(), { taskComments: cutScope([1]) });
    const both = await drawnBody(tree(), { taskComments: cutScope([0, 1]) });
    const none = await drawnBody(tree(), { taskComments: EMPTY_CUT });
    expect([first, second, both, none].map(({ html }) => commentsShown(html))).toEqual([
      1, 1, 0, 2,
    ]);
    expect(first.html).not.toBe(second.html);
    for (const drawn of [first, second, both, none]) expect(drawn.kept).toBe(true);
  });
});
