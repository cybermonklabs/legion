import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { answerVersionReviews } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { Artifact, ArtifactReview, Version } from "../../api/types";
import { highlightRing } from "../../theme/classes";
import { ArtifactHeader } from "./ArtifactHeader";

afterEach(cleanup);

const artifact: Artifact = {
  created_at: "2026-09-09T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: "CORE-1",
  kind: "doc",
  name: "spec.md",
  primary: true,
  project: "CORE",
  ref_key: "CORE-1/spec",
  session_id: null,
  slug: "spec",
  versions: [],
};

function renderHeader(highlight: boolean) {
  return render(
    <QueryClientProvider client={new QueryClient()}>
      <MemoryRouter>
        <ArtifactHeader
          artifact={artifact}
          highlight={highlight}
          isClosed={false}
          showVersionPicker
          version={undefined}
        >
          <p>the document</p>
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );
}

test("the header carries data-highlighted for as long as it carries the ring", async () => {
  await onFakeClock(async () => {
    const view = renderHeader(true);

    try {
      const header = screen.getByTestId("artifact-header");
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      await tick(1_900);
      expect(header.className).toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(true);

      await tick(200);
      expect(header.className).not.toContain(highlightRing);
      expect(header.hasAttribute("data-highlighted")).toBe(false);
    } finally {
      view.unmount();
    }
  });
});

test("a header with no landing highlight carries neither the ring nor the mark", () => {
  const view = renderHeader(false);

  try {
    const header = screen.getByTestId("artifact-header");
    expect(header.className).not.toContain(highlightRing);
    expect(header.hasAttribute("data-highlighted")).toBe(false);
  } finally {
    view.unmount();
  }
});

test("a landing highlight that comes again shows the ring for two seconds again, and one taken away ends it at once", async () => {
  const client = new QueryClient();
  const page = (highlight: boolean) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ArtifactHeader
          artifact={artifact}
          highlight={highlight}
          isClosed={false}
          showVersionPicker
          version={undefined}
        >
          <p>the document</p>
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );
  await onFakeClock(async () => {
    const view = render(page(false));
    try {
      const header = screen.getByTestId("artifact-header");
      const ringed = () => header.hasAttribute("data-highlighted");
      expect(ringed()).toBe(false);
      view.rerender(page(true));
      expect(ringed()).toBe(true);
      expect(header.className).toContain(highlightRing);
      await tick(1_000);
      view.rerender(page(true));
      await tick(1_100);
      expect(ringed()).toBe(false);
      view.rerender(page(false));
      view.rerender(page(true));
      expect(ringed()).toBe(true);
      view.rerender(page(false));
      expect(ringed()).toBe(false);
      expect(header.className).not.toContain(highlightRing);
    } finally {
      view.unmount();
    }
  });
});

function version(number: number): Version {
  return {
    authors: [{ id: "alice", kind: "user" }],
    created_at: "2026-09-09T00:00:00Z",
    named: false,
    number,
    summary: null,
  };
}

test("the version list's last row reads a failed page again, then the older versions", async () => {
  const user = userEvent.setup();
  const listArtifactVersions = spyOn(api, "listArtifactVersions")
    .mockRejectedValueOnce(new ApiError(400, { code: "INVALID", error: "refused" }))
    .mockResolvedValueOnce({ items: [version(3), version(2)], limit: 2, offset: 0, total: 3 })
    .mockResolvedValueOnce({ items: [version(1)], limit: 2, offset: 2, total: 3 });
  const view = render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <MemoryRouter>
        <ArtifactHeader
          artifact={artifact}
          highlight={false}
          showVersionPicker
          toolbar={{
            artifactId: artifact.id,
            connection: "connected",
            copyBlockLink: () => Promise.resolve(true),
            isNamingVersion: false,
            pending: undefined,
            requestNamedVersion: () => {},
            versionCount: 3,
            versions: [version(3)],
          }}
          version={undefined}
        >
          {null}
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );

  try {
    await user.click(screen.getByRole("button", { name: /^Version/ }));
    await user.click(await screen.findByRole("button", { name: "Retry loading versions" }));
    expect(await screen.findByRole("option", { name: "Version 2" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Load older versions" }));
    expect(await screen.findByRole("option", { name: "Version 1" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Load older versions" })).not.toBeInTheDocument();
    expect(listArtifactVersions.mock.calls.map(([, offset]) => offset)).toEqual([0, 0, 2]);
  } finally {
    view.unmount();
    listArtifactVersions.mockRestore();
  }
});

test("a document's page of an old version reviews nothing and says how to review the current one", async () => {
  const user = userEvent.setup();
  const review = answerVersionReviews().mockImplementation(
    () => Promise.withResolvers<ArtifactReview>().promise
  );
  const header = (shown: number | undefined) => (
    <QueryClientProvider client={client}>
      <MemoryRouter>
        <ArtifactHeader
          artifact={{
            ...artifact,
            approval: { carries_version: null, latest_version: 4, state: "awaiting" },
          }}
          highlight={false}
          showVersionPicker
          version={shown}
        >
          {null}
        </ArtifactHeader>
      </MemoryRouter>
    </QueryClientProvider>
  );
  const client = new QueryClient();
  const view = render(header(3));
  const reason = "This page shows version 3. Open the current version to review it.";
  for (const name of ["Approve", "Request changes"]) {
    const button = screen.getByRole("button", { description: reason, name });
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveAttribute("title", reason);
    await user.click(button);
    expect(button).toHaveFocus();
    await user.keyboard("{Enter}");
    act(() => button.blur());
    act(() => {
      button.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, detail: 1 }));
    });
    expect(button, `${name}: a press in Safari, which gives a button no focus`).toHaveFocus();
  }
  expect(screen.getByText(reason)).toBeVisible();
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(review).not.toHaveBeenCalled();

  for (const shown of [4, undefined]) {
    view.rerender(header(shown));
    expect(screen.queryByText(/^This page shows version/u)).toBeNull();
    for (const name of ["Approve", "Request changes"]) {
      expect(screen.getByRole("button", { name })).not.toHaveAttribute("aria-disabled");
    }
  }
  await user.click(screen.getByRole("button", { name: "Approve" }));
  await waitFor(() => expect(review.mock.calls.map(([, version]) => version)).toEqual(["4"]));
});
