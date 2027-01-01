import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import { cleanup, type RenderResult, waitFor } from "@testing-library/react";
import { HttpResponse, http } from "msw";

import { answerRequests } from "../../../__tests__/network";
import { api } from "../../../api/client";
import type { Artifact, IssueDetails } from "../../../api/types";
import { answerTreeRead } from "../../conversation-tree/tree-fixtures";
import { viewNodes } from "../../conversation-tree/views/view-fixtures";
import { decision, KEY } from "../../decision-card/decision-fixture";
import {
  artifact,
  decisionsRead,
  issueDetails,
  SPEC_DOCUMENT,
} from "../decisions-filter/decisions-fixtures";
import { presetPath } from "../issue-address";
import { drawAtBrowserEntry, stubReads } from "./stage-fixtures";

let stubs: { mockRestore(): void }[] = [];

beforeEach(() => {
  stubs = stubReads();
  answerRequests(
    http.get("/api/v1/artifacts/:id", () => HttpResponse.json({}, { status: 404 })),
    http.get("/api/v1/artifacts/:id/text", () => HttpResponse.json({}, { status: 404 })),
    http.get("/api/v1/me/documents/:id/read", () => HttpResponse.json({}, { status: 404 }))
  );
});

afterEach(() => {
  try {
    cleanup();
  } finally {
    for (const stub of stubs) stub.mockRestore();
    stubs = [];
  }
});

type Views = "both" | "today" | "tree" | "wait";

function written(document: Artifact): Artifact {
  return { ...document, versions: [{ number: 1, size: 40 } as never] };
}

function issueWith(documents: boolean): IssueDetails {
  const verification = {
    ...artifact("artifact-verification", "verification-md"),
    role: "verification",
  };
  return {
    ...issueDetails(),
    artifacts: documents
      ? [written(SPEC_DOCUMENT), written(verification as Artifact)]
      : [SPEC_DOCUMENT],
    verification_artifact_id: documents ? verification.id : "",
  };
}

function drawViews(view: "decisions" | "spec" | "verification", views: Views): RenderResult {
  if (views !== "today") window.localStorage.removeItem("dispatch.conversation.page:alice");
  if (views === "wait") {
    stubs.push(spyOn(api, "get").mockImplementation((() => new Promise(() => {})) as never));
  } else {
    stubs.push(answerTreeRead(viewNodes()));
  }
  if (view === "decisions") {
    stubs.push(spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([decision("b1")])));
  }
  const asked = views === "both" || views === "wait" ? "?conversation=tree" : "";
  return drawAtBrowserEntry(`${presetPath(KEY, view)}${asked}`, issueWith(views !== "tree"));
}

const DRAWN = {
  decisions: { document: "[data-decision]", tree: "decisions" },
  spec: { document: "[data-document-place]", tree: "spec" },
  verification: {
    document: '[data-testid="verification-tab"], [data-testid="verification-empty"]',
    tree: "verification",
  },
} as const;

function parts(stage: RenderResult, view: keyof typeof DRAWN): string {
  const { document, tree } = DRAWN[view];
  const drawn = [
    stage.container.querySelector(`[data-tree-view="${tree}"]`) === null ? "" : "tree",
    stage.container.querySelector(document) === null ? "" : "document",
  ];
  return drawn.filter((part) => part !== "").join(" and ") || "nothing";
}

const EXPECTED: Readonly<Record<keyof typeof DRAWN, Readonly<Record<Views, string>>>> = {
  decisions: {
    both: "tree and document",
    today: "document",
    tree: "tree and document",
    wait: "nothing",
  },
  spec: { both: "tree and document", today: "document", tree: "tree", wait: "nothing" },
  verification: { both: "tree and document", today: "document", tree: "document", wait: "nothing" },
};

for (const view of ["spec", "verification", "decisions"] as const) {
  for (const views of ["tree", "today", "both"] as const) {
    test(`${view} where the issue draws ${views} draws the ${EXPECTED[view][views]}`, async () => {
      const stage = drawViews(view, views);
      await waitFor(() => expect(parts(stage, view)).toBe(EXPECTED[view][views]));
    });
  }

  test(`${view} draws neither the tree's view nor the document while the read that decides them is out`, async () => {
    const stage = drawViews(view, "wait");
    await waitFor(() =>
      expect(
        stage.container.querySelector(`[data-view-${view}], #issue-verification-panel`)
      ).not.toBeNull()
    );
    expect(parts(stage, view)).toBe(EXPECTED[view].wait);
  });
}
