import { afterEach, beforeAll, beforeEach, expect, type Mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { waitFor } from "@testing-library/react";

import { type IssueWithDocuments, linkedIssues } from "../../__tests__/linked-issues";
import renderedAnswers from "../../../../../contracts/fixtures/rendered-answers.json";
import { renderWithQueries as render } from "../../__tests__/query-provider";
import { ApiError, api } from "../../api/client";
import { MarkdownBody } from "./MarkdownBody";
import { warmMarkdownRenderer } from "./markdown-engine";
import { flushTasks } from "./parse-worker-fixture";
import { WHOLE_TEXT } from "./task-comments";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issues = new Map(renderedAnswers.issues.map((issue) => [issue.key, issue]));
const documents = new Map(
  renderedAnswers.documents.map((doc) => [`${doc.owner}/${doc.slug}`, doc])
);

const MONTHS = [
  "Jan",
  "Feb",
  "Mar",
  "Apr",
  "May",
  "Jun",
  "Jul",
  "Aug",
  "Sep",
  "Oct",
  "Nov",
  "Dec",
] as const;

let getIssueSummary: Mock<typeof linkedIssues.read>;
let getProjectDocumentSummary: Mock<typeof api.getProjectDocumentSummary>;

beforeEach(() => {
  getIssueSummary = spyOn(linkedIssues, "read").mockImplementation(async (key) => {
    const issue = issues.get(key);
    if (issue === undefined) {
      throw new ApiError(404, { code: "NOT_FOUND", error: `the fixture holds no issue ${key}` });
    }
    return { ...issue, documents: [], status: issue.status as IssueWithDocuments["status"] };
  });
  getProjectDocumentSummary = spyOn(api, "getProjectDocumentSummary").mockImplementation(
    async (project, slug) => {
      const doc = documents.get(`${project}/${slug}`);
      if (doc === undefined) {
        throw new ApiError(404, {
          code: "ARTIFACT_NOT_FOUND",
          error: `the fixture holds no document ${project}/${slug}`,
        });
      }
      return {
        id: `artifact-${project}-${slug}`,
        kind: "doc",
        latest_version: 1,
        name: doc.name,
        project: doc.owner,
        slug: doc.slug,
      };
    }
  );
});

afterEach(() => {
  getIssueSummary.mockRestore();
  getProjectDocumentSummary.mockRestore();
});

function formatUtcHover(at: Date): string {
  const day = at.getUTCDate();
  const month = MONTHS[at.getUTCMonth()];
  const year = at.getUTCFullYear();
  const hh = String(at.getUTCHours()).padStart(2, "0");
  const mm = String(at.getUTCMinutes()).padStart(2, "0");
  const ss = at.getUTCSeconds();
  const clock = ss === 0 ? `${hh}:${mm}` : `${hh}:${mm}:${String(ss).padStart(2, "0")}`;
  return `${day} ${month} ${year}, ${clock} UTC`;
}

function readChip(chip: Element): string {
  const parts: string[] = [];
  for (const child of chip.children) {
    if (child.getAttribute("aria-hidden") === "true") {
      continue;
    }
    const text = child.textContent?.trim() ?? "";
    if (text !== "") {
      parts.push(text);
    }
  }
  return parts.join(" · ");
}

function readChipHover(chip: Element): string | null {
  const full = chip.getAttribute("title");
  if (full === null) {
    return null;
  }
  const titleText = chip.querySelector("[data-testid='item-chip-title']")?.textContent ?? "";
  if (titleText === "") {
    return full;
  }
  if (full === titleText) {
    return null;
  }
  const prefix = `${titleText} · `;
  return full.startsWith(prefix) ? full.slice(prefix.length) : full;
}

function readTime(time: Element): string {
  const words = readChildren(time);
  const chip = time.querySelector("[data-testid='item-chip']");
  const hover = chip !== null ? readChipHover(chip) : time.getAttribute("title");
  if (hover === null || hover === "") {
    return words;
  }
  const datetime = time.getAttribute("datetime");
  if (datetime !== null) {
    const parsed = new Date(datetime);
    if (!Number.isNaN(parsed.getTime()) && hover === parsed.toLocaleString()) {
      return `${words} (${formatUtcHover(parsed)})`;
    }
  }
  return `${words} (${hover})`;
}

function readChildren(parent: Node): string {
  let out = "";
  for (const child of parent.childNodes) {
    out += readNode(child);
  }
  return out;
}

function readNode(node: Node): string {
  if (node.nodeType === Node.TEXT_NODE) {
    return node.textContent ?? "";
  }
  if (!(node instanceof Element)) {
    return "";
  }
  if (node.getAttribute("data-testid") === "item-chip") {
    return readChip(node);
  }
  if (node.tagName === "TIME") {
    return readTime(node);
  }
  return readChildren(node);
}

for (const answer of renderedAnswers.answers) {
  test(`the bar draws ${answer.name} as packages/contracts' rendered-answers fixture says`, async () => {
    const expected = answer.rendered.replaceAll("[", "").replaceAll("]", "");
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MarkdownBody
        chips
        taskComments={WHOLE_TEXT}
        markdown={answer.markdown}
        referenceText=""
        softBreaks="line"
        surface="agent-turn-text"
      />,
      {
        wrapper: ({ children }) => (
          <QueryClientProvider client={client}>{children}</QueryClientProvider>
        ),
      }
    );
    try {
      await waitFor(() =>
        expect(readNode(view.container).replace(/\s+/gu, " ").trim()).toBe(expected)
      );
      await waitFor(() => expect(client.isFetching()).toBe(0));
      await flushTasks();
      expect(readNode(view.container).replace(/\s+/gu, " ").trim()).toBe(expected);
    } finally {
      view.unmount();
    }
  });
}
