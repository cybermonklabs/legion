import { afterEach, beforeAll, beforeEach, describe, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  AskRead,
  DisplayTree,
  IssueReferenceSummary,
  IssueReferenceSummaryDocument,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the `error` events below are a picture failing to load, which user-event has no form for.
import { act, fireEvent, waitFor, within } from "@testing-library/react";
import type { Window as HappyDOMWindow } from "happy-dom";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { quietConsoleError } from "../../__tests__/act-warnings";
import { displayTree } from "../../__tests__/display-trees";
import { issueSummary, pictureDocument } from "../../__tests__/document-rows";
import { graphNodeFields } from "../../__tests__/graph-fixture";
import { type PageTasks, stepPageTasks } from "../../__tests__/page-tasks";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { relativeTimeLabel } from "../../components/list/relative-time";
import { TextAskBlockCard } from "../doc/TextAskBlockCard";
import { selectionMarkdown } from "../threads/selection-markdown";
import { MarkdownBody } from "./MarkdownBody";
import { TextAskCard } from "./markdown-cards";
import { setParseDeadline, warmMarkdownRenderer } from "./markdown-engine";
import { markdownWorkerThreshold } from "./markdown-worker-threshold";
import { PictureViewerHost } from "./PictureViewer";
import {
  flushTasks,
  type InstalledParseWorker,
  installFakeParseWorker,
  restoreParseWorker,
} from "./parse-worker-fixture";
import { blockQuery } from "./reference-queries";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { parseIssueListReference } from "./routes";
import {
  type ClassifyStandaloneParagraph,
  StandaloneParagraphClassifier,
} from "./standalone-paragraphs";
import { cutScope, EMPTY_CUT, type TaskCommentScope, WHOLE_TEXT } from "./task-comments";
import {
  COMMENT,
  DRAWING_CASES,
  FORMS,
  formTree,
  htmlValues,
  withoutFormComments,
} from "./task-form-drawing-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function withQueries(children: ReactNode): ReactNode {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>;
}

test("the preserving document paint keeps a standalone paragraph outlet through a prose edit", async () => {
  const literal = "dispatch://issues?project=CORE";
  const classify: ClassifyStandaloneParagraph = (source) => {
    if (parseIssueListReference(source) === undefined) return undefined;
    return {
      kind: "issue-query",
      placement: "replace",
      children: (ordinal) => <span data-testid={`query-${ordinal}`}>Query {ordinal}</span>,
    };
  };
  const paint = (intro: string, enabled = true) => (
    <StandaloneParagraphClassifier.Provider value={classify}>
      <MarkdownBody
        markdown={`${intro}\n\n${literal}\n\n<${literal}>\n\nSee ${literal} here.\n\n[Named query](${literal})\n\n> ${literal}\n\n\`${literal}\``}
        resolveReferences={false}
        standaloneParagraphs={enabled}
        taskComments={WHOLE_TEXT}
      />
    </StandaloneParagraphClassifier.Provider>
  );
  const view = render(paint("Before"));
  try {
    const body = within(view.container);
    const first = await body.findByTestId("query-1");
    const second = await body.findByTestId("query-2");
    const host = first.parentElement;
    expect(host?.dataset.standaloneParagraph).toBe("issue-query-1");
    expect(body.queryByTestId("query-3")).toBeNull();
    expect(body.getByText(`See ${literal} here.`)).toBeInTheDocument();
    expect(body.getByText("Named query")).toBeInTheDocument();
    view.rerender(paint("After"));
    await body.findByText("After");
    expect(body.getByTestId("query-1")).toBe(first);
    expect(body.getByTestId("query-2")).toBe(second);
    expect(first.parentElement).toBe(host);
    view.rerender(paint("Control", false));
    await body.findByText("Control");
    expect(body.queryByTestId("query-1")).toBeNull();
    expect(body.queryByTestId("query-2")).toBeNull();
  } finally {
    view.unmount();
  }
});

const picture: IssueReferenceSummaryDocument = {
  id: "artifact-shot",
  kind: "image",
  latest_version: 2,
  name: "shot.png",
  primary: false,
  slug: "shot-png",
};

const face = (session: string, slug: string): Artifact => ({
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: session, kind: "session" },
  id: "artifact-face",
  issue_key: null,
  kind: "image",
  name: "face.png",
  primary: false,
  project: "",
  ref_key: `agent/${session}/${slug}`,
  session_id: session,
  slug,
  versions: [],
});

const testWindow = window as unknown as HappyDOMWindow;
let pageBefore = "about:blank";

describe("Dispatch pictures", () => {
  let worker: InstalledParseWorker;
  const records: { mockRestore(): void }[] = [];

  beforeEach(() => {
    records.push(
      spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
        ...issueSummary([
          picture,
          { ...picture, id: "artifact-notes", name: "notes.pdf", slug: "notes-pdf" },
        ]),
        key,
      })),
      spyOn(api, "getProjectDocumentSummary").mockImplementation(async (project, slug) => ({
        id: "artifact-plan",
        kind: "image",
        latest_version: 3,
        name: "plan.png",
        project,
        slug,
      })),
      spyOn(api, "getAgentArtifact").mockImplementation(async (session, slug) =>
        face(session, slug)
      )
    );
    worker = installFakeParseWorker();
    pageBefore = window.location.href;
    testWindow.happyDOM.setURL("https://dispatch.test/issues/CORE-1/conversation");
  });

  afterEach(() => {
    for (const record of records.splice(0)) record.mockRestore();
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
      expect(shot).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/1");
      expect(shot).toHaveAttribute("loading", "lazy");
      const classes = shot.className.split(" ");
      expect(classes).toEqual(
        expect.arrayContaining(["max-w-full", "w-auto", "h-auto", "object-contain"])
      );
      expect(classes.some((name) => name.startsWith("max-h-"))).toBe(false);
      expect(shot.closest("a")?.getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png?v=1");
      const plan = within(view.container).getByRole("img", { name: "plan-png" });
      expect(plan).toHaveAttribute("src", "/api/v2/artifacts/artifact-plan/versions/3");
      expect(plan.closest("a")?.getAttribute("href")).toBe(
        "/projects/CORE/documents/plan-png?version=3"
      );
      const face = within(view.container).getByRole("img", { name: "face.png" });
      expect(face).toHaveAttribute("src", "/api/v2/artifacts/artifact-face/versions/2");
      expect(face.closest("a")?.getAttribute("href")).toBe("/agents/ses-1/artifacts/face-png?v=2");
    } finally {
      view.unmount();
    }
  });

  test("a held body asks for no linked picture, and its release draws each inside its link", async () => {
    const markdown =
      '[![shot.png](dispatch://CORE-1/artifact/shot-png@v1)](https://docs.example/artifact "artifact link title")\n\n' +
      '[![chart](https://images.example/chart.png)](https://docs.example/chart "web link title")';
    const tree = displayTree(markdown);
    const draw = (held: boolean) => (
      <ReferenceReadsHeld.Provider value={held}>
        <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={tree} />
      </ReferenceReadsHeld.Provider>
    );
    const view = render(draw(true));
    try {
      await waitFor(() =>
        expect(view.container.querySelector("[data-dispatch-picture]")).not.toBeNull()
      );
      expect(
        view.container.querySelector("[data-dispatch-picture]")?.closest("a")?.getAttribute("title")
      ).toBe("artifact link title");
      expect(view.container.querySelector("img[src]")).toBeNull();
      expect(
        view.container
          .querySelector('img[data-held-image-src="https://images.example/chart.png"]')
          ?.closest("a")
          ?.getAttribute("href")
      ).toBe("https://docs.example/chart");
      view.rerender(draw(false));
      const artifact = await within(view.container).findByRole("img", { name: "shot.png" });
      const web = within(view.container).getByRole("img", { name: "chart" });
      expect(artifact).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/1");
      expect(artifact.closest("a")).toHaveAttribute("href", "https://docs.example/artifact");
      expect(web).toHaveAttribute("src", "https://images.example/chart.png");
      expect(web.closest("a")).toHaveAttribute("href", "https://docs.example/chart");
      expect(view.container.querySelector("[data-held-image-src]")).toBeNull();
    } finally {
      view.unmount();
    }
  });

  const SHOT = "![shot.png](dispatch://CORE-1/artifact/shot-png@v1)";
  for (const [name, markdown, quoted = markdown] of [
    ["a web picture", "[![chart](https://images.example/chart.png)](https://docs.example/chart)"],
    [
      "a web picture linked to an issue",
      "[![chart](https://images.example/chart.png)](dispatch://CORE-2)",
    ],
    ["an artifact picture", `[${SHOT}](https://docs.example/chart)`],
    ["an artifact picture linked to an issue", `[${SHOT}](dispatch://CORE-2)`],
    ["an artifact picture with no link", SHOT],
    [
      "a picture at an old address by slug",
      "![shot.png](/api/v1/issues/CORE-1/artifacts/shot-png/versions/1)",
      SHOT,
    ],
  ] as const) {
    test(`a quote of ${name} keeps the picture and the link it has`, async () => {
      const view = render(
        withQueries(
          <MarkdownBody
            markdown={markdown}
            taskComments={WHOLE_TEXT}
            tree={displayTree(markdown)}
          />
        )
      );
      try {
        const image = await within(view.container).findByRole("img");
        const range = document.createRange();
        range.selectNode(image);
        expect(selectionMarkdown(range, view.container)).toEqual([quoted]);
      } finally {
        view.unmount();
      }
    });
  }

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
      expect(stored).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/1");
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
      expect(face).toHaveAttribute("src", "/api/v2/artifacts/artifact-face/versions/1");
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
      expect(thumbnail?.getAttribute("src")).toBe("/api/v2/artifacts/artifact-shot/versions/1");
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
      expect(shot).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/2");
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
      act(() => {
        queryClient.setQueryData(
          ["issue-summary", "CORE-1"],
          issueSummary([{ ...picture, latest_version: 3 }])
        );
      });
      const v3 = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(v3).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/3");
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
    const viewer = render(<PictureViewerHost />);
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
      act(() => {
        shot.dispatchEvent(click);
      });
      expect(click.defaultPrevented).toBe(true);
      const lightbox = document.querySelector<HTMLElement>('[data-testid="picture-lightbox"]');
      expect(lightbox?.getAttribute("role")).toBe("dialog");
      expect(lightbox?.getAttribute("aria-modal")).toBe("true");
      expect(lightbox?.querySelector("img")?.getAttribute("src")).toBe(
        "/api/v2/artifacts/artifact-shot/versions/1"
      );
      act(() => {
        lightbox?.dispatchEvent(new MouseEvent("click", { bubbles: true }));
      });
      expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();

      act(() => {
        shot.dispatchEvent(new MouseEvent("click", { bubbles: true, button: 0, cancelable: true }));
      });
      expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
      view.unmount();
      expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
    } finally {
      view.unmount();
      viewer.unmount();
    }
  });

  test("a plain reference whose thumbnail cannot load drops it and keeps the title", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(
      issueSummary([picture])
    );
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
        expect(image?.getAttribute("src")).toBe("/api/v2/artifacts/artifact-shot/versions/99");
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

  test("ten pictures that pin a version of one issue's files share one read of the issue", async () => {
    const files = Array.from({ length: 10 }, (_, index) => pictureDocument(`shot-${index}`));
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary(files));
    getIssueSummary.mockClear();
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={files
            .map(({ name, slug }) => `![${name}](dispatch://CORE-1/artifact/${slug}@v1)`)
            .join("\n\n")}
        />
      )
    );

    try {
      const shots = await within(view.container).findAllByRole("img");
      expect(shots.map((shot) => shot.getAttribute("src"))).toEqual(
        files.map(({ id }) => `/api/v2/artifacts/${id}/versions/1`)
      );
      expect(getIssueSummary).toHaveBeenCalledTimes(1);
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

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
      expect(shot).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/1");
      expect(shot.closest("a")?.getAttribute("href")).toBe(`/issues/CORE-1/artifacts/${slug}?v=1`);
      const link = await within(view.container).findByRole("link", { name: "design" });
      expect(link).toHaveAttribute("href", `/issues/CORE-1/artifacts/${slug}`);
      expect(link).toHaveAttribute("data-dispatch-ref", `dispatch://CORE-1/artifact/${slug}`);
    } finally {
      getArtifactText.mockRestore();
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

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

  test("a rendered Plan link keeps its task address when the reference status arrives", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown="Read [*Review task*](/issues/CORE-1/plan?task=t2)."
        />
      )
    );

    try {
      const link = await within(view.container).findByRole("link", { name: /Review task/ });
      await waitFor(() => expect(link.querySelector("[data-status-glyph]")).toBeInTheDocument());
      expect(link).toHaveAttribute("href", "/issues/CORE-1/plan?task=t2");
      expect(link).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1");
      expect(link.querySelector("em")).toHaveTextContent("Review task");
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test.each(["/issues/CORE-1/plan?task=t2", "dispatch://CORE-1/plan"])(
    "an absent Plan target stays unlinked when retained Markdown changes the task from %s",
    async (initialHref) => {
      const getIssueSummary = spyOn(api, "getIssueSummary").mockRejectedValue(
        new ApiError(404, { code: "NOT_FOUND", error: "no issue" })
      );
      const view = render(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`Read [*Review task*](${initialHref}).`}
          preservePaintedNodes
        />
      );

      try {
        await waitFor(() => {
          const link = view.container.querySelector("[data-dispatch-missing]");
          expect(link).toHaveTextContent("Review task");
        });
        const anchor = view.container.querySelector("a[data-dispatch-missing]");
        expect(within(view.container).queryByRole("link")).toBeNull();
        view.rerender(
          <MarkdownBody
            taskComments={WHOLE_TEXT}
            markdown={"Read [*Review task*](/issues/CORE-1/plan?task=t3).\n\nUpdated address."}
            preservePaintedNodes
          />
        );
        await within(view.container).findByText("Updated address.");
        expect(within(view.container).queryByRole("link")).toBeNull();
        const repainted = view.container.querySelector("a[data-dispatch-missing]");
        expect(repainted).toHaveTextContent("Review task");
        expect(repainted === anchor).toBe(true);

        getIssueSummary.mockResolvedValue(issueSummary([]));
        await act(() => view.client.invalidateQueries({ queryKey: ["issue-summary", "CORE-1"] }));
        const restored = await within(view.container).findByRole("link", { name: /Review task/ });
        expect(restored === anchor).toBe(true);
        expect(restored).toHaveAttribute("href", "/issues/CORE-1/plan?task=t3");
        expect(restored).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1");
        expect(restored).toHaveAttribute(
          "data-dispatch-authored-link",
          "https://dispatch.test/issues/CORE-1/plan?task=t3"
        );
        const words = restored.querySelector("em")?.lastChild;
        if (!(words instanceof Text)) {
          throw new Error("The restored Plan link has no emphasized words.");
        }
        const selected = document.createRange();
        selected.setStart(words, 7);
        selected.setEnd(words, 11);
        expect(selectionMarkdown(selected, view.container)).toEqual([
          "[*task*](https://dispatch.test/issues/CORE-1/plan?task=t3)",
        ]);
        expect(restored).not.toHaveAttribute("data-dispatch-href");
      } finally {
        getIssueSummary.mockRestore();
        view.unmount();
      }
    }
  );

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

  const linkedBody = (picture: string, link: string) => {
    const markdown = `See [${picture}](${link}) here.`;
    return (
      <MarkdownBody markdown={markdown} taskComments={WHOLE_TEXT} tree={displayTree(markdown)} />
    );
  };

  test("a linked picture from another website is drawn inside its link", async () => {
    const view = render(
      withQueries(linkedBody("![chart](https://example.com/a.png)", 'https://u.com "lt"'))
    );

    try {
      const image = await within(view.container).findByRole("img", { name: "chart" });
      expect(image.closest("a")?.getAttribute("href")).toBe("https://u.com");
      expect(image.closest("a")?.getAttribute("title")).toBe("lt");
      expect(view.container.querySelectorAll("a")).toHaveLength(1);
    } finally {
      view.unmount();
    }
  });

  test("a linked Dispatch picture at a version is drawn inside the link's one anchor, whose click it is", async () => {
    const view = render(
      withQueries(
        <>
          {linkedBody("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)", 'https://u.com "lt"')}
          <PictureViewerHost />
        </>
      )
    );

    try {
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(shot).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/1");
      expect(shot.closest("a")?.getAttribute("href")).toBe("https://u.com");
      expect(shot.closest("a")?.getAttribute("title")).toBe("lt");
      expect(view.container.querySelectorAll("a")).toHaveLength(1);
      const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      act(() => {
        shot.dispatchEvent(click);
      });
      expect(click.defaultPrevented).toBe(false);
      expect(document.querySelector('[data-testid="picture-lightbox"]')).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("a linked Dispatch picture whose link goes nowhere opens in full, and names its own page where it fails", async () => {
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => {
      if (key === "CORE-1") return issueSummary([picture]);
      throw new ApiError(404, { code: "NOT_FOUND", error: `No issue ${key}` });
    });
    const view = render(
      withQueries(
        <>
          {linkedBody("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)", "dispatch://CORE-404")}
          <PictureViewerHost />
        </>
      )
    );

    try {
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      await waitFor(() => expect(shot.closest("a")).not.toHaveAttribute("href"));
      const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      act(() => {
        shot.dispatchEvent(click);
      });
      expect(click.defaultPrevented).toBe(true);
      expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
      fireEvent.error(shot);
      const page = await within(view.container).findByRole("link", { name: "shot.png" });
      expect(page).toHaveAttribute("href", "/issues/CORE-1/artifacts/shot-png?v=1");
      expect(within(view.container).queryByRole("img")).not.toBeInTheDocument();
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a linked Dispatch picture that pins no version is its short form inside the link until its latest version is read", async () => {
    const summaryRead = Promise.withResolvers<IssueReferenceSummary>();
    const getIssueSummary = spyOn(api, "getIssueSummary").mockImplementation(
      () => summaryRead.promise
    );
    const view = render(
      withQueries(linkedBody("![shot.png](dispatch://CORE-1/artifact/shot-png)", "https://u.com"))
    );

    try {
      const words = await within(view.container).findByText("CORE-1 shot-png");
      expect(words.tagName).toBe("SPAN");
      expect(words.closest("a")?.getAttribute("href")).toBe("https://u.com");
      expect(view.container.querySelectorAll("a")).toHaveLength(1);
      await waitFor(() => expect(getIssueSummary).toHaveBeenCalled());
      await act(async () => {
        summaryRead.resolve(issueSummary([picture]));
      });
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(shot).toHaveAttribute("src", "/api/v2/artifacts/artifact-shot/versions/2");
      expect(shot.closest("a")?.getAttribute("href")).toBe("https://u.com");
      expect(within(view.container).queryByText("CORE-1 shot-png")).not.toBeInTheDocument();
    } finally {
      getIssueSummary.mockRestore();
      view.unmount();
    }
  });

  test("a linked Dispatch picture whose version fails is its short form inside the link", async () => {
    const view = render(
      withQueries(linkedBody("![notes](dispatch://CORE-1/artifact/notes-pdf@v1)", "https://u.com"))
    );

    try {
      const image = await within(view.container).findByRole("img", { name: "notes" });
      fireEvent.error(image);
      const words = await within(view.container).findByText("CORE-1 notes-pdf");
      expect(words.tagName).toBe("SPAN");
      expect(words.closest("a")?.getAttribute("href")).toBe("https://u.com");
      expect(view.container.querySelectorAll("a")).toHaveLength(1);
      expect(within(view.container).queryByRole("img")).not.toBeInTheDocument();
    } finally {
      view.unmount();
    }
  });

  test("a picture linked to dispatch:// keeps its picture inside a link to the issue's page", async () => {
    const view = render(
      withQueries(
        <>
          {linkedBody("![chart](https://example.com/a.png)", "dispatch://CORE-2")}
          {linkedBody("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)", "dispatch://CORE-2")}
        </>
      )
    );

    try {
      for (const name of ["chart", "shot.png"]) {
        const image = await within(view.container).findByRole("img", { name });
        const link = image.closest("a");
        expect(link?.getAttribute("href"), name).toBe("/issues/CORE-2");
        expect(link?.getAttribute("data-dispatch-ref"), name).toBe("dispatch://CORE-2");
        expect(link?.parentElement?.closest("a") ?? null, name).toBeNull();
      }
      expect(view.container.querySelectorAll("a")).toHaveLength(2);
    } finally {
      view.unmount();
    }
  });

  test("a link no text link would draw is no anchor: the picture is drawn as an unlinked one", async () => {
    const view = render(
      withQueries(
        <>
          {linkedBody("![chart](https://example.com/a.png)", "javascript:alert(1)")}
          {linkedBody("![shot.png](dispatch://CORE-1/artifact/shot-png@v1)", "javascript:alert(1)")}
          <PictureViewerHost />
        </>
      )
    );

    try {
      const chart = await within(view.container).findByRole("img", { name: "chart" });
      expect(chart.closest("a")).toBeNull();
      const shot = await within(view.container).findByRole("img", { name: "shot.png" });
      expect(shot.closest("a")?.getAttribute("href")).toBe("/issues/CORE-1/artifacts/shot-png?v=1");
      expect(view.container.querySelector('[href^="javascript"]')).toBeNull();
      const click = new MouseEvent("click", { bubbles: true, button: 0, cancelable: true });
      act(() => {
        shot.dispatchEvent(click);
      });
      expect(click.defaultPrevented).toBe(true);
      expect(document.querySelector('[data-testid="picture-lightbox"]')).not.toBeNull();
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

function withAskCard(children: ReactNode): ReactNode {
  return (
    <MemoryRouter future={{ v7_relativeSplatPath: true, v7_startTransition: true }}>
      <TextAskCard.Provider value={TextAskBlockCard}>{children}</TextAskCard.Provider>
    </MemoryRouter>
  );
}

const textOnlyLine =
  "This question is text: it must be opened as an ask before anyone can answer it.";

function answerControls(shell: HTMLElement): Element[] {
  return Array.from(shell.querySelectorAll("button, input, textarea, select"));
}

const askBody = "Which one?\n\n- A: first\n- B: second\n:::\n";

function findAskShell(container: HTMLElement): Promise<HTMLElement> {
  return waitFor(() => {
    const shell = container.querySelector<HTMLElement>('section[data-proof-block-type="ask"]');
    expect(shell).not.toBeNull();
    return shell as HTMLElement;
  });
}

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
    expect(line?.previousElementSibling).toBe(footer.querySelector("[data-dispatch-ask-record]"));
    expect(answerControls(shell)).toHaveLength(0);
  } finally {
    view.unmount();
  }
});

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
    expect(
      Array.from(view.container.querySelectorAll("strong"), (strong) => strong.textContent)
    ).toEqual(["it", "it"]);
    await waitFor(() => expect(fallbackMark(view.container)).toBeNull());
  } finally {
    view.unmount();
  }
});

test("raw unsupported HTML renders as literal text with no element created", async () => {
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
      expect(pinned).toHaveAttribute("href", "/issues/CORE-1/artifacts/design-md?v=2#b-p1")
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
    expect(getReferences).toHaveBeenCalledWith(block("b2"), { view: "node" });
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

test("a link at an old file address keeps its words, adds no read, and is quoted as it was written", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
  const address = "/api/v1/issues/CORE-1/artifacts/shot-png/versions/1";
  const bare = `${window.location.origin}${address}`;
  const markdown = `see [the shot](${address}), ${bare} and \`${address}\``;
  const view = render(withQueries(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />));
  try {
    const page = "/issues/CORE-1/artifacts/shot-png?v=1";
    for (const name of ["the shot", bare]) {
      expect(await within(view.container).findByRole("link", { name })).toHaveAttribute(
        "href",
        page
      );
    }
    expect(view.container.querySelector("code")?.textContent).toBe(address);
    const range = document.createRange();
    range.selectNodeContents(view.container);
    expect(selectionMarkdown(range, view.container)).toEqual([markdown]);
    expect(getIssueSummary).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a reader who is refused the file of a picture at an old address sees the caption alone", async () => {
  const issue = Promise.withResolvers<IssueReferenceSummary>();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockReturnValue(issue.promise);
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="![the shot](/api/v1/issues/CORE-1/artifacts/shot-png/versions/1)"
      />
    )
  );
  try {
    await within(view.container).findByRole("link", { name: "the shot" });
    await act(async () =>
      issue.reject(new ApiError(404, { code: "NOT_FOUND", error: "No issue CORE-1" }))
    );
    expect(within(view.container).queryByRole("img")).not.toBeInTheDocument();
    expect(view.container.textContent).toBe("the shot");
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a picture at another website's address of the same form is drawn from that website", async () => {
  const address = "https://elsewhere.test/api/v1/issues/CORE-1/artifacts/shot-png/versions/1";
  const view = render(
    withQueries(
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown={`![shot](${address}) [the shot](${address})`}
      />
    )
  );
  try {
    expect(await within(view.container).findByRole("img", { name: "shot" })).toHaveAttribute(
      "src",
      address
    );
    expect(within(view.container).getByRole("link", { name: "the shot" })).toHaveAttribute(
      "href",
      address
    );
  } finally {
    view.unmount();
  }
});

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
  const view = render(
    <QueryClientProvider client={queryClient}>
      <MarkdownBody
        taskComments={WHOLE_TEXT}
        markdown="see [the ask](dispatch://CORE-1/ask/ask-1) for details"
      />
    </QueryClientProvider>
  );

  try {
    const link = await within(view.container).findByRole("link", { name: "the ask" });
    expect(link).toHaveAttribute("href", "/issues/CORE-1/asks/ask-1");
    expect(link).toHaveAttribute("data-dispatch-ref", "dispatch://CORE-1/ask/ask-1");
    expect(getAsk).toHaveBeenCalledWith("ask-1");
  } finally {
    getAsk.mockRestore();
    view.unmount();
  }
});

test.each(["requirement", "check"])(
  "words that cite a %s are plain words with no tab stop where no tree holds it",
  async (kind) => {
    const view = render(
      withQueries(
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={`It follows [the rollout rule](dispatch://${kind}/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10), as [the docs](https://docs.example) say.`}
        />
      )
    );
    try {
      await within(view.container).findByRole("link", { name: "the docs" });
      expect(view.container.textContent).toContain("the rollout rule");
      expect(
        within(view.container)
          .getAllByRole("link")
          .map((link) => link.textContent)
      ).toEqual(["the docs"]);
      expect(view.container.querySelector("[tabindex]")).toBeNull();
    } finally {
      view.unmount();
    }
  }
);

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

    for (const text of ["done", "todo", "one", "two", "child", "mixed"]) {
      const item = taskStartingWith(text);
      expect(item.querySelector("p")).toBeNull();
      expect(Array.from(item.childNodes, (node) => node.nodeName)).toEqual(["INPUT", "#text"]);
      expect(item.lastChild?.textContent).toBe(text);
    }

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

function markdownElement(container: HTMLElement): HTMLElement {
  return container.firstElementChild as HTMLElement;
}

function pendingMark(container: HTMLElement): string | null {
  return markdownElement(container).getAttribute("data-markdown-pending");
}

function fallbackMark(container: HTMLElement): string | null {
  return markdownElement(container).getAttribute("data-markdown-fallback");
}

function sourceMark(container: HTMLElement): string | null {
  return markdownElement(container).getAttribute("data-markdown-source");
}

function topItems(container: HTMLElement): HTMLElement[] {
  return Array.from(markdownElement(container).querySelectorAll<HTMLElement>(":scope > ul > li"));
}

const longItems = Math.ceil(markdownWorkerThreshold / "- x\n".length) + 200;

function longBody(lead: string): string {
  return `${lead}\n\n${"- x\n".repeat(longItems)}`;
}

const paragraphs = Math.ceil(markdownWorkerThreshold / "x\n\n".length) + 200;

function paragraphBody(lead: string): string {
  return `${lead}\n\n${"x\n\n".repeat(paragraphs)}`;
}

function topParagraphs(container: HTMLElement): HTMLElement[] {
  return Array.from(markdownElement(container).querySelectorAll<HTMLElement>(":scope > p"));
}

function looseText(container: HTMLElement): string {
  return Array.from(markdownElement(container).childNodes)
    .filter((node) => node.nodeName === "#text")
    .map((node) => node.textContent ?? "")
    .join("");
}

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

function heldWhenEmptied(counts: readonly number[]): number {
  let at = counts.lastIndexOf(0);
  while (at > 0 && counts[at - 1] === counts[at] + 1) {
    at -= 1;
  }
  return counts[at];
}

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

function firstRepaintBatch(clock: PageTasks, container: HTMLElement, before: number): number {
  clock.stepUntil(() => topParagraphs(container).length > before);
  return topParagraphs(container).length;
}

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
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(view.container.textContent).toBe(markdown);
      expect(fallbackMark(view.container)).toBeNull();
      expect(sourceMark(view.container)).toBe("true");
      expect(topItems(view.container)).toHaveLength(0);

      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
      await waitFor(() => expect(sourceMark(view.container)).toBeNull());
      expect(view.container.textContent).not.toContain("- x");
    } finally {
      view.unmount();
    }
  });

  test("marks an inline body's literal text while the worker parses it and where its tree is refused", async () => {
    const worker = installFakeParseWorker();
    const markdown = longBody("A one-line reason the worker is parsing");
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} variant="inline" />
    );

    try {
      await waitFor(() => expect(pendingMark(view.container)).toBe("true"));
      expect(view.container.textContent).toBe(markdown);
      expect(sourceMark(view.container)).toBe("true");

      await act(() => worker.answer(0));
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(sourceMark(view.container)).toBeNull();

      const text = "A reason read under a later build's schema.";
      const refused: DisplayTree = {
        type: "doc",
        content: [
          {
            type: "paragraph",
            content: [{ type: "text", text, marks: [{ type: "aMarkOfALaterSchema" }] }],
          },
        ],
      };
      const logged = quietConsoleError();
      try {
        view.rerender(
          <MarkdownBody taskComments={WHOLE_TEXT} markdown={text} tree={refused} variant="inline" />
        );
        expect(logged).toHaveBeenCalled();
      } finally {
        logged.mockRestore();
      }
      expect(fallbackMark(view.container)).toBe("true");
      expect(view.container.textContent).toBe(text);
      expect(sourceMark(view.container)).toBe("true");
    } finally {
      view.unmount();
    }
  });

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

  test("rebuilds a body holding a picture, which its own parser writes a null title for", async () => {
    const worker = installFakeParseWorker();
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
      expect(sourceMark(view.container)).toBeNull();

      await act(() => worker.answer(1));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems + 50));
      expect(topItems(view.container).at(-1)?.textContent).toBe("y");
      await waitFor(() => expect(pendingMark(view.container)).toBeNull());
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
    }
  });

  test("grows through a stream whose frames outrun the worker, a parse behind it", async () => {
    const worker = installFakeParseWorker();
    const frames = [0, 1, 2, 3, 4].map(
      (frame) => `${longBody("A turn the worker cannot keep up with")}${"- y\n".repeat(frame * 20)}`
    );
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[0]} />);

    try {
      await worker.waitForRequests(1);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[1]} />);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[2]} />);
      await act(() => worker.answer(0));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems));
      expect(pendingMark(view.container)).toBe("true");

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[3]} />);
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[4]} />);
      await act(() => worker.answer(1));
      await waitFor(() => expect(topItems(view.container)).toHaveLength(longItems + 40));
      expect(pendingMark(view.container)).toBe("true");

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
    const clock = stepPageTasks();
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={first} preservePaintedNodes />
    );
    const removed = nodesRemovedDuring(markdownElement(view.container));

    try {
      await clock.land("answer 0", worker.answer(0));
      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 1);
      const original = topParagraphs(view.container);

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} preservePaintedNodes />
      );
      await clock.land("answer 1", worker.answer(1));
      expect(topParagraphs(view.container).length).toBeLessThan(original.length + added);

      const count = firstRepaintBatch(clock, view.container, original.length);
      expect(count).toBeLessThan(original.length + added);
      expect(pendingMark(view.container)).toBe("true");
      clock.stepUntil(() => topParagraphs(view.container).length === original.length + added);
      clock.stepUntil(() => pendingMark(view.container) === null);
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
      clock.restore();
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
    const clock = stepPageTasks();
    const view = render(
      <MarkdownBody taskComments={WHOLE_TEXT} markdown={first} preservePaintedNodes />
    );

    try {
      clock.stepUntil(() => sourceMark(view.container) === "true");
      await clock.land("answer 0", worker.answer(0));
      expect(firstRepaintBatch(clock, view.container, 0)).toBeLessThan(paragraphs + 1);
      expect(sourceMark(view.container)).toBeNull();
      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 1);
      const lead = topParagraphs(view.container)[0];

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} preservePaintedNodes />
      );
      await clock.land("answer 1", worker.answer(1));
      const count = firstRepaintBatch(clock, view.container, paragraphs + 1);
      expect(count).toBeLessThan(paragraphs + 1 + added);
      expect(pendingMark(view.container)).toBe("true");
      expect(topParagraphs(view.container)[0]).toBe(lead);

      view.rerender(
        <MarkdownBody taskComments={WHOLE_TEXT} markdown={editedAgain} preservePaintedNodes />
      );
      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 1 + added);
      clock.stepUntil(() => pendingMark(view.container) === "true");
      expect(fallbackMark(view.container)).toBeNull();
      expect(topParagraphs(view.container).at(-1)?.textContent).toBe("y");
      expect(topParagraphs(view.container)[0]).toBe(lead);

      await clock.land("answer 2", worker.answer(2));
      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 51 + added);
      clock.stepUntil(() => pendingMark(view.container) === null);
      expect(fallbackMark(view.container)).toBeNull();
      expect(topParagraphs(view.container).at(-1)?.textContent).toBe("z");
      expect(topParagraphs(view.container)[0]).toBe(lead);
    } finally {
      view.unmount();
      clock.restore();
    }
  });

  test("writes no text beside a paint filling a freshly mounted element when a frame arrives", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A turn a reader opened while it streamed");
    const grown = `${first}${"y\n\n".repeat(50)}`;
    const clock = stepPageTasks();
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      clock.stepUntil(() => pendingMark(view.container) === "true");
      expect(looseText(view.container)).toBe(first);
      expect(topParagraphs(view.container)).toHaveLength(0);
      expect(sourceMark(view.container)).toBe("true");

      await clock.land("answer 0", worker.answer(0));
      const landed = firstRepaintBatch(clock, view.container, 0);
      expect(landed).toBeLessThan(paragraphs + 1);
      expect(sourceMark(view.container)).toBeNull();

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={grown} />);
      expect(looseText(view.container).length).toBe(0);
      expect(topParagraphs(view.container).length).toBeGreaterThanOrEqual(landed);

      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 1);
      expect(looseText(view.container).length).toBe(0);
      expect(pendingMark(view.container)).toBe("true");
      expect(fallbackMark(view.container)).toBeNull();

      await clock.land("answer 1", worker.answer(1));
      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 51);
      expect(looseText(view.container).length).toBe(0);
      clock.stepUntil(() => pendingMark(view.container) === null);
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
      clock.restore();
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

      await clock.land("answer 0", worker.answer(0));
      clock.stepUntil(() => pendingMark(view.container) === null);
      expect(
        within(element).getByText("The new worker frame.", { selector: "strong" })
      ).toBeInTheDocument();
      expect(topParagraphs(view.container)).toHaveLength(original.length + 1);
      expect(looseText(view.container)).toBe("");
      expect(fallbackMark(view.container)).toBeNull();
      expect(completed).toBe(1);
    } finally {
      view.unmount();
      clock.restore();
    }
  });

  test("holds none or all of the body it was reading while a part-built paint is replaced", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A body a reader is reading");
    const edited = `${first}${"y\n\n".repeat(50)}`;
    const editedAgain = `${edited}${"z\n\n".repeat(50)}`;
    const clock = stepPageTasks();
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      await clock.land("answer 0", worker.answer(0));
      clock.stepUntil(() => topParagraphs(view.container).length === paragraphs + 1);

      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} />);
      await clock.land("answer 1", worker.answer(1));
      clock.stepUntil(() => topParagraphs(view.container).length < paragraphs + 1);

      const changes = paragraphCounts(markdownElement(view.container));
      view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={editedAgain} />);
      await clock.land("answer 2", worker.answer(2));

      const seen: number[] = [];
      const held = (): number => topParagraphs(view.container).length;
      clock.stepUntil(() => {
        if (held() === paragraphs + 101) return true;
        seen.push(held());
        return false;
      });
      seen.push(held());
      const filling = seen.findIndex((count) => count !== paragraphs + 1);
      expect(seen.slice(0, filling)).toEqual(seen.slice(0, filling).map(() => paragraphs + 1));
      expect(seen.slice(filling)).toEqual([...seen.slice(filling)].sort((a, b) => a - b));
      expect(new Set(seen.slice(filling)).size).toBe(seen.length - filling);
      expect(heldWhenEmptied(changes())).toBe(paragraphs + 1);
    } finally {
      view.unmount();
      clock.restore();
    }
  });

  test("puts the mark back with the literal text when a paint replacing it is cut short", async () => {
    const worker = installFakeParseWorker();
    const first = paragraphBody("A long turn the reader is waiting on");
    const edited = `A turn edited short\n\n${"y\n\n".repeat(600)}`;
    expect(edited.length).toBeLessThanOrEqual(markdownWorkerThreshold);
    const clock = stepPageTasks();
    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={first} />);

    try {
      clock.stepUntil(() => sourceMark(view.container) === "true");
      await clock.land("answer 0", worker.answer(0));
      expect(firstRepaintBatch(clock, view.container, 0)).toBeLessThan(paragraphs + 1);
      expect(sourceMark(view.container)).toBeNull();

      let now = performance.now();
      const clockReads = spyOn(performance, "now").mockImplementation(() => {
        now += 1_000;
        return now;
      });
      try {
        view.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={edited} />);
      } finally {
        clockReads.mockRestore();
      }
      expect(looseText(view.container)).toBe(first);
      expect(topParagraphs(view.container)).toHaveLength(0);
      expect(sourceMark(view.container)).toBe("true");

      expect(firstRepaintBatch(clock, view.container, 0)).toBeLessThan(601);
      expect(sourceMark(view.container)).toBeNull();
      clock.stepUntil(() => pendingMark(view.container) === null);
      expect(topParagraphs(view.container)).toHaveLength(601);
      expect(looseText(view.container)).toBe("");
      expect(fallbackMark(view.container)).toBeNull();
    } finally {
      view.unmount();
      clock.restore();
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
    const clock = stepPageTasks();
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
      await clock.land("answer 0", worker.answer(0));
      clock.stepUntil(() => pendingMark(view.container) === null);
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
      await clock.land("answer 1", worker.answer(1));
      const count = firstRepaintBatch(clock, view.container, original.length + 50);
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
      await clock.land("answer 2", worker.answer(2));
      clock.stepUntil(() => pendingMark(view.container) === null);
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
      clock.restore();
    }
  });

  test("marks a body painted in slices from the answer cache as pending until its last piece", async () => {
    const worker = installFakeParseWorker();
    const markdown = paragraphBody("A body the engine has already parsed");
    const first = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    await act(() => worker.answer(0));
    await waitFor(() => expect(topParagraphs(first.container)).toHaveLength(paragraphs + 1));
    first.unmount();

    const view = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
    try {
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
      expect(items.some((item) => item.querySelector("p") !== null)).toBe(false);
    } finally {
      view.unmount();
    }
  });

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

  test("formats a long body drawn again after 31 other long bodies were parsed, asking the worker nothing", async () => {
    const worker = installFakeParseWorker();
    const bodies = Array.from(
      { length: 32 },
      (_, at) => `Part ${at + 1} of the band\n\n${"word ".repeat(450)}`
    );
    const first = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={bodies[0]} />);
    try {
      await act(() => worker.answer(0));
      await waitFor(() => expect(topParagraphs(first.container)).toHaveLength(2));
    } finally {
      first.unmount();
    }

    const others = render(
      bodies
        .slice(1)
        .map((markdown) => (
          <MarkdownBody key={markdown} taskComments={WHOLE_TEXT} markdown={markdown} />
        ))
    );
    try {
      for (let at = 1; at < bodies.length; at += 1) {
        await act(() => worker.answer(at));
      }
    } finally {
      others.unmount();
    }
    expect(worker.requests.map(({ markdown }) => markdown)).toEqual(bodies);

    const back = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={bodies[0]} />);
    try {
      expect(pendingMark(back.container)).toBeNull();
      expect(sourceMark(back.container)).toBeNull();
      expect(topParagraphs(back.container)).toHaveLength(2);
      await flushTasks();
      expect(worker.requests).toHaveLength(bodies.length);
    } finally {
      back.unmount();
    }
  });

  test("formats each long part of the band drawn again after a turn among them streamed through 35 worker frames, asking the worker nothing", async () => {
    const worker = installFakeParseWorker();
    const band = Array.from(
      { length: 18 },
      (_, at) => `Part ${at + 1} of the band\n\n${"word ".repeat(450)}`
    );
    const frames = Array.from(
      { length: 35 },
      (_, at) => `A turn streaming among the band\n\n${"word ".repeat(450)}${"\n\nmore".repeat(at)}`
    );
    const parts = render(
      band.map((markdown) => (
        <MarkdownBody key={markdown} taskComments={WHOLE_TEXT} markdown={markdown} />
      ))
    );
    try {
      for (let at = 0; at < band.length; at += 1) {
        await act(() => worker.answer(at));
      }
    } finally {
      parts.unmount();
    }

    const turn = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[0]} />);
    try {
      await act(() => worker.answer(band.length));
      await waitFor(() => expect(pendingMark(turn.container)).toBeNull());
      for (let frame = 1; frame < frames.length; frame += 2) {
        turn.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[frame]} />);
        turn.rerender(<MarkdownBody taskComments={WHOLE_TEXT} markdown={frames[frame + 1]} />);
        await act(() => worker.answer(band.length + frame));
        await act(() => worker.answer(band.length + frame + 1));
        await waitFor(() => expect(pendingMark(turn.container)).toBeNull());
      }
    } finally {
      turn.unmount();
    }
    expect(worker.requests.map(({ markdown }) => markdown)).toEqual([...band, ...frames]);

    for (const markdown of band) {
      const back = render(<MarkdownBody taskComments={WHOLE_TEXT} markdown={markdown} />);
      try {
        expect(pendingMark(back.container)).toBeNull();
        expect(sourceMark(back.container)).toBeNull();
        expect(topParagraphs(back.container)).toHaveLength(2);
      } finally {
        back.unmount();
      }
    }
    await flushTasks();
    expect(worker.requests).toHaveLength(band.length + frames.length);
  });
});

describe("the task form's comment", () => {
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

test("a body drawn with chips draws each link to an issue as its chip, and any other reference as its words", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-7",
    project: "DEMO",
    status: "done",
    title: "Map the lunar craters",
  });
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown="Mapped in [DEMO-7](dispatch://DEMO-7), as [its spec](dispatch://DEMO-7/spec) says."
      referenceText=""
    />
  );
  try {
    const chip = await view.findByTestId("item-chip");
    await waitFor(() => expect(chip.textContent).toBe("DEMO-7DoneMap the lunar craters"));
    expect(chip.closest("a")).toHaveAttribute("href", "/issues/DEMO-7");
    expect(view.getAllByTestId("item-chip")).toHaveLength(1);
    const links = view.getAllByRole("link");
    expect(links).toHaveLength(2);
    expect(within(links[1] as HTMLElement).queryByTestId("item-chip")).toBeNull();
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a body drawn with chips keeps pictures linked to the issue before and after its text chip", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-7",
    project: "DEMO",
    status: "done",
    title: "Map the lunar craters",
  });
  const view = render(
    <MarkdownBody
      chips
      markdown={
        "[![before](https://example.com/before.png)](dispatch://DEMO-7) " +
        "[DEMO-7](dispatch://DEMO-7) " +
        "[![after](https://example.com/after.png)](dispatch://DEMO-7)"
      }
      referenceText=""
      taskComments={WHOLE_TEXT}
    />
  );
  try {
    const chip = await view.findByTestId("item-chip");
    await waitFor(() => expect(chip.textContent).toBe("DEMO-7DoneMap the lunar craters"));
    expect(view.getAllByTestId("item-chip")).toHaveLength(1);
    for (const name of ["before", "after"]) {
      const image = await view.findByRole("img", { name });
      const anchor = image.closest("a");
      expect(anchor).toHaveAttribute("href", "/issues/DEMO-7");
      expect(anchor).toHaveAccessibleName(name);
      expect(anchor?.textContent).toBe("");
      expect(anchor?.childNodes).toHaveLength(1);
    }
    expect(chip.closest("a")).toHaveAttribute("href", "/issues/DEMO-7");
    expect(view.getAllByRole("link")).toHaveLength(3);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a body drawn with chips draws an issue's chip at its first link, and a later link to it as its words", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-7",
    project: "DEMO",
    status: "done",
    title: "Map the lunar craters",
  });
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown="Mapped in [DEMO-7](dispatch://DEMO-7); the notes of [DEMO-7](dispatch://DEMO-7) say why."
      referenceText=""
    />
  );
  try {
    const chip = await view.findByTestId("item-chip");
    await waitFor(() => expect(chip.textContent).toBe("DEMO-7DoneMap the lunar craters"));
    expect(view.getAllByTestId("item-chip")).toHaveLength(1);
    const links = view.getAllByRole("link");
    expect(links.map((link) => link.getAttribute("href"))).toEqual([
      "/issues/DEMO-7",
      "/issues/DEMO-7",
    ]);
    expect(links[1]?.textContent).toBe("DEMO-7");
    expect(view.container.textContent).toBe(
      "Mapped in DEMO-7DoneMap the lunar craters; the notes of DEMO-7 say why."
    );
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a body drawn with chips draws the chip in place of its link's words formatted in part, and a later link keeps its own", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-7",
    project: "DEMO",
    status: "done",
    title: "Map the lunar craters",
  });
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown="Mapped in [see **DEMO-7**](dispatch://DEMO-7); the notes of [*DEMO-7* again](dispatch://DEMO-7) say why."
      referenceText=""
    />
  );
  try {
    const chip = await view.findByTestId("item-chip");
    await waitFor(() => expect(chip.textContent).toBe("DEMO-7DoneMap the lunar craters"));
    expect(view.getAllByTestId("item-chip")).toHaveLength(1);
    const links = view.getAllByRole("link");
    expect(links[0]?.textContent).toBe("DEMO-7DoneMap the lunar craters");
    expect(links[1]?.textContent).toBe("DEMO-7 again");
    expect(links[1]?.firstElementChild?.tagName).toBe("EM");
    expect(view.container.textContent).toBe(
      "Mapped in DEMO-7DoneMap the lunar craters; the notes of DEMO-7 again say why."
    );
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a body drawn with chips keeps the punctuation after a chip against it, on its line", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-7",
    project: "DEMO",
    status: "done",
    title: "Map the lunar craters",
  });
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown="It needs a map, [DEMO-7](/issues/DEMO-7). Then [DEMO-7](/issues/DEMO-7) again."
      referenceText=""
    />
  );
  try {
    const chip = await view.findByTestId("item-chip");
    await waitFor(() => expect(chip.textContent).toBe("DEMO-7DoneMap the lunar craters"));
    const line = chip.closest("[data-chip-line]");
    if (line === null) throw new Error("the chip and its full stop share no line");
    expect(line.className).toBe("whitespace-nowrap");
    expect(line.textContent).toBe("DEMO-7DoneMap the lunar craters.");
    expect(line.firstElementChild).toBe(chip.closest("a"));
    const mark = line.querySelector("[data-chip-mark]");
    expect(mark?.textContent).toBe(".");
    expect(mark?.className).toBe("-ml-px");
    expect(mark?.previousElementSibling).toBe(chip.closest("a"));
    expect(view.container.textContent).toBe(
      "It needs a map, DEMO-7DoneMap the lunar craters. Then DEMO-7 again."
    );
    expect(view.container.querySelectorAll("[data-chip-line]")).toHaveLength(1);
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a chip that a possessive follows draws its key without the title and keeps the 's against it", async () => {
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-1",
    project: "DEMO",
    status: "in_progress",
    title: "Board redesign",
  });
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown="The table shows each of [DEMO-1](/issues/DEMO-1)'s open sub-issues."
      referenceText=""
    />
  );
  try {
    const chip = await view.findByTestId("item-chip");
    await waitFor(() => expect(chip.title).toBe("Board redesign"));
    expect(chip.querySelector('[data-testid="item-chip-title"]')).toBeNull();
    const line = chip.closest("[data-chip-line]");
    expect(line?.textContent).toBe("DEMO-1In progress's");
    expect(view.container.textContent).toBe(
      "The table shows each of DEMO-1In progress's open sub-issues."
    );
  } finally {
    view.unmount();
    getIssueSummary.mockRestore();
  }
});

test("a time link draws as a time showing its words with the full date on hover, and a bad one as its words", async () => {
  await warmMarkdownRenderer();
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown="Bob wrote [5 days ago](dispatch-time:2026-11-18T11:35:00Z), then [later](dispatch-time:last-week)."
      referenceText=""
      softBreaks="line"
    />
  );
  try {
    await waitFor(() => expect(view.container.querySelector("time")).not.toBeNull());
    const time = view.container.querySelector("time");
    expect(time?.textContent).toBe("5 days ago");
    expect(time?.getAttribute("datetime")).toBe("2026-11-18T11:35:00Z");
    expect(time?.getAttribute("title")).toBe(new Date("2026-11-18T11:35:00Z").toLocaleString());
    expect(view.container.querySelectorAll("time")).toHaveLength(1);
    expect(view.container.querySelector("a")).toBeNull();
    expect(view.container.textContent).toBe("Bob wrote 5 days ago, then later.");
  } finally {
    view.unmount();
  }
});

test("a time link that asks for how long ago draws that, counted from now, with the full date on hover", async () => {
  await warmMarkdownRenderer();
  const instant = new Date(Math.floor((Date.now() - 3 * 24 * 3_600_000) / 60_000) * 60_000)
    .toISOString()
    .replace(".000Z", "Z");
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown={`It moved to review [28 December, 08:30 UTC](dispatch-time:${instant}?ago).`}
      referenceText=""
      softBreaks="line"
    />
  );
  try {
    const ago = relativeTimeLabel(new Date(instant), Date.now());
    await waitFor(() => expect(view.container.querySelector("time")?.textContent).toBe(ago));
    const time = view.container.querySelector("time");
    expect(time?.getAttribute("datetime")).toBe(instant);
    expect(time?.getAttribute("title")).toBe(new Date(instant).toLocaleString());
    expect(view.container.textContent).toBe(`It moved to review ${ago}.`);
  } finally {
    view.unmount();
  }
});

test("a time link draws the words the model wrote, not words made from its instant", async () => {
  await warmMarkdownRenderer();
  const instant = "2026-04-20T09:00:00Z";
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown={`The export broke [last spring](dispatch-time:${instant}).`}
      referenceText=""
      softBreaks="line"
    />
  );
  try {
    await waitFor(() => expect(view.container.querySelector("time")).not.toBeNull());
    const time = view.container.querySelector("time");
    expect(time?.textContent).toBe("last spring");
    expect(time?.getAttribute("datetime")).toBe(instant);
    expect(time?.getAttribute("title")).toBe(new Date(instant).toLocaleString());
    expect(view.container.textContent).toBe("The export broke last spring.");
  } finally {
    view.unmount();
  }
});

test("a time link whose words are an issue's key draws that issue's chip, with the time on hover", async () => {
  await warmMarkdownRenderer();
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue({
    documents: [],
    key: "DEMO-17",
    project: "DEMO",
    status: "backlog",
    title: "PDF export: fonts missing on mobile",
  });
  const instant = "2026-10-10T09:00:00Z";
  const chipWords = "DEMO-17BacklogPDF export: fonts missing on mobile";
  try {
    for (const referenceText of ["", "DEMO-17"]) {
      const view = render(
        <MarkdownBody
          chips
          taskComments={WHOLE_TEXT}
          markdown={`Nothing has moved on [DEMO-17](dispatch-time:${instant}).`}
          referenceText={referenceText}
          softBreaks="line"
        />
      );
      try {
        const chip = await waitFor(() => {
          const drawn = view.getByTestId("item-chip");
          expect(drawn.textContent).toBe(chipWords);
          return drawn;
        });
        expect(chip).toHaveAttribute(
          "title",
          `PDF export: fonts missing on mobile · ${new Date(instant).toLocaleString()}`
        );
        expect(chip.closest("a")).toHaveAttribute("href", "/issues/DEMO-17");
        expect(chip.closest("time")).toHaveAttribute("datetime", instant);
        expect(view.getAllByTestId("item-chip")).toHaveLength(1);
        expect(chip.closest("[data-chip-line]")?.textContent).toBe(`${chipWords}.`);
        expect(view.container.textContent).toBe(`Nothing has moved on ${chipWords}.`);
      } finally {
        view.unmount();
      }
    }
  } finally {
    getIssueSummary.mockRestore();
  }
});

test("a link whose title is cut draws no second full stop after its …, and draws it again once the title is whole", async () => {
  await warmMarkdownRenderer();
  const text =
    "Does a reply in the side panel start a new turn, or is it the same turn as the last one?";
  const reference = "dispatch://CORE-1/spec#b-p1";
  const node = {
    ...graphNodeFields(),
    block_id: "p1",
    changed_version: 1,
    document: "dispatch://CORE-1/spec",
    id: "CORE-1/spec#p1",
    issue_key: "CORE-1",
    kind: "block" as const,
    project: "CORE",
    ref: reference,
    text,
    text_tree: displayTree(text),
  };
  const getIssueSummary = spyOn(api, "getIssueSummary").mockResolvedValue(issueSummary([]));
  const read = Promise.withResolvers<Awaited<ReturnType<typeof api.getReferences>>>();
  const getReferences = spyOn(api, "getReferences").mockReturnValue(read.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MarkdownBody
      chips
      taskComments={WHOLE_TEXT}
      markdown={`Asked in [${reference}](${reference}). Pick one.`}
      referenceText=""
      softBreaks="line"
    />,
    {
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  try {
    const link = await view.findByRole("link", { name: reference });
    expect(view.container.textContent).toBe(`Asked in ${reference}. Pick one.`);
    read.resolve({ edges: [], node });
    await waitFor(() =>
      expect(link.textContent).toBe("Does a reply in the side panel start a new turn, or is it th…")
    );
    expect(view.container.textContent).toBe(
      "Asked in Does a reply in the side panel start a new turn, or is it th… Pick one."
    );

    const reworded = "One turn or two";
    act(() =>
      client.setQueryData(blockQuery(reference).queryKey, (answer) =>
        answer === undefined
          ? answer
          : { ...answer, node: { ...node, text: reworded, text_tree: displayTree(reworded) } }
      )
    );
    await waitFor(() => expect(link.textContent).toBe(reworded));
    expect(view.container.textContent).toBe(`Asked in ${reworded}. Pick one.`);
  } finally {
    view.unmount();
    getReferences.mockRestore();
    getIssueSummary.mockRestore();
  }
});
