import { afterEach, beforeAll, expect, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerRoute, answerVersionReviews } from "../../__tests__/send-answers";
import { ApiError, type WriteBounds } from "../../api/client";
import type { Artifact, ArtifactReview } from "../../api/types";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/write-store";
import { ApprovalChip } from "./ApprovalChip";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const clients: QueryClient[] = [];

afterEach(() => {
  cleanup();
  for (const client of clients.splice(0)) writesOf(client).clear();
});

const REASON = "Name the rollback path.";
const MOVED =
  "the review would record version 4 of Design notes, not version 3: read version 4 and review it";
const NOTHING_RECORDED = `Nothing was recorded: ${MOVED}`;
const CORNER_MOVED = "Not saved because a newer version of the document was saved";

type Documents = NonNullable<Artifact["approval"]>["documents"];
type Body = { readonly state: string; readonly reason?: string | null };

interface Sent {
  readonly key: string | undefined;
  readonly version: number | undefined;
}

function dispatch(documents?: Documents) {
  const recorded: { reason?: string | null; state: string; version: number }[] = [];
  const sent: Sent[] = [];
  const served = {
    answers: "none" as "none" | "stopped" | "all",
    latest: 3,
    read: undefined as Promise<void> | undefined,
    recorded,
    sent,
    document: (): Artifact => ({
      approval: {
        carries_version: null,
        documents,
        latest_version: served.latest,
        state: recorded.at(-1)?.state === "approved" ? "approved" : "awaiting",
        version: recorded.at(-1)?.version,
      },
      created_at: "2026-09-09T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "CORE-1",
      kind: "doc",
      name: "Design notes",
      primary: false,
      project: "CORE",
      ref_key: "CORE-1/design-notes",
      session_id: null,
      slug: "design-notes",
      versions: [],
    }),
  };
  const review = (version: number | undefined, input: Body, bounds: WriteBounds) => {
    sent.push({ key: bounds.key, version });
    if (served.answers === "none") return new Promise<ArtifactReview>(() => {});
    if (served.answers === "stopped") return Promise.reject(new SendStoppedError());
    if (version !== undefined && version !== served.latest) {
      return Promise.reject(new ApiError(409, { code: "REVIEW_VERSION_MOVED", error: MOVED }));
    }
    recorded.push({ ...input, version: served.latest });
    return Promise.resolve({} as ArtifactReview);
  };
  answerVersionReviews().mockImplementation((_id, version, input, bounds) =>
    review(Number(version), input, bounds)
  );
  answerRoute<(id: string, input: Body, bounds: WriteBounds) => Promise<ArtifactReview>>(
    "POST",
    "/api/v1/artifacts/*/reviews"
  ).mockImplementation((_id, input, bounds) => review(undefined, input, bounds));
  return served;
}

type Dispatch = ReturnType<typeof dispatch>;

function Page({ served }: { readonly served: Dispatch }): ReactNode {
  const { data } = useQuery({
    queryFn: async () => {
      await served.read;
      return served.document();
    },
    queryKey: ["artifact", "artifact-1"],
  });
  return (
    <>
      <PendingWritesIndicator />
      <div data-testid="title">
        {data === undefined ? null : <ApprovalChip artifact={data} variant="header" />}
      </div>
    </>
  );
}

function open(served: Dispatch, client: QueryClient = signedInClient(), issuePage = false) {
  clients.push(client);
  const page = <Page served={served} />;
  const view = render(
    <QueryClientProvider client={client}>
      {issuePage ? <NoTooltips>{page}</NoTooltips> : page}
    </QueryClientProvider>
  );
  return { client, view };
}

async function save(served: Dispatch, client: QueryClient): Promise<void> {
  served.latest += 1;
  await act(() => client.invalidateQueries({ queryKey: ["artifact", "artifact-1"] }));
}

const title = () => within(screen.getByTestId("title"));
const corner = () => within(screen.getByTestId("pending-writes"));
const dialog = () => within(screen.getByRole("dialog", { name: "Request changes" }));

async function requestChanges(user: UserEvent, reason: string): Promise<void> {
  await user.click(await title().findByRole("button", { name: "Request changes" }));
  await user.click(dialog().getByLabelText("Reason"));
  await user.paste(reason);
}

const submitChanges = (user: UserEvent) =>
  user.click(dialog().getByRole("button", { name: "Request changes" }));

async function reloaded(served: Dispatch, press: () => Promise<void>, issuePage = false) {
  const before = open(served, undefined, issuePage);
  await press();
  await waitFor(() => expect(served.sent).toHaveLength(1));
  const key = served.sent[0]?.key ?? "";
  const kept = keptWriteOf(key);
  before.view.unmount();
  writesOf(before.client).clear();
  served.answers = "all";
  served.latest = 4;
  const { client } = reloadWith(key, kept);
  open(served, client, issuePage);
  return { client, key };
}

for (const from of ["the title", "Pending changes"] as const) {
  for (const reload of [false, true]) {
    test(`a Retry of an unanswered Approve from ${from}${reload ? " after a reload" : ""} names the version that was approved, and once a newer one is saved it approves nothing and says so`, async () => {
      const user = userEvent.setup();
      const served = dispatch();
      const approve = async () =>
        user.click(await title().findByRole("button", { name: "Approve" }));
      let key: string | undefined;
      if (reload) {
        ({ key } = await reloaded(served, approve));
      } else {
        served.answers = "stopped";
        const { client } = open(served);
        await approve();
        await title().findByRole("button", { name: "Retry" });
        key = served.sent[0]?.key;
        served.answers = "all";
        await save(served, client);
      }

      const at = from === "the title" ? title : corner;
      await user.click(await at().findByRole("button", { name: "Retry" }));
      if (from === "the title") {
        expect((await title().findByRole("alert")).textContent).toBe(NOTHING_RECORDED);
        expect(screen.queryByTestId("pending-writes")).toBeNull();
      } else {
        await corner().findByText(`${CORNER_MOVED}: Approval on Design notes`);
        expect(corner().queryByRole("button", { name: "Retry" })).toBeNull();
      }
      expect(served.sent).toEqual([
        { key, version: 3 },
        { key, version: 3 },
      ]);
      expect(served.recorded).toEqual([]);

      await waitFor(() =>
        expect(title().getByRole("button", { name: "Approve" })).not.toHaveAttribute(
          "aria-disabled"
        )
      );
      await approve();
      await title().findByRole("button", { name: "Approved v4" });
      expect(served.recorded).toEqual([{ state: "approved", version: 4 }]);
      expect(title().queryByRole("alert")).toBeNull();
    });
  }
}

test("Approve on a page that has not drawn a newer version yet approves nothing, reads the document again and approves the new version on the next press", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  open(served);
  const approve = await title().findByRole("button", { name: "Approve" });
  served.latest = 4;
  await user.click(approve);
  expect((await title().findByRole("alert")).textContent).toBe(NOTHING_RECORDED);
  expect(served.recorded).toEqual([]);
  expect(screen.queryByTestId("pending-writes")).toBeNull();

  await user.click(title().getByRole("button", { name: "Approve" }));
  await title().findByRole("button", { name: "Approved v4" });
  expect(served.sent.map(({ version }) => version)).toEqual([3, 4]);
});

test.each(["Approve", "Request changes"] as const)(
  "after a newer version refused it, %s waits until that version is on the page",
  async (action) => {
    const user = userEvent.setup();
    const served = dispatch();
    served.answers = "all";
    open(served);
    await title().findByRole("button", { name: "Approve" });
    const press = async () => {
      if (action === "Approve") await user.click(title().getByRole("button", { name: action }));
      else await submitChanges(user);
    };
    if (action === "Request changes") await requestChanges(user, REASON);
    served.latest = 4;
    const read = Promise.withResolvers<void>();
    served.read = read.promise;
    await press();

    const place = action === "Approve" ? title : dialog;
    expect((await place().findByRole("alert")).textContent).toBe(NOTHING_RECORDED);
    const busy = action === "Approve" ? "Approve" : "Reading the document…";
    const waits = () => {
      expect(place().getByRole("button", { name: busy })).toHaveAttribute("aria-disabled", "true");
    };
    waits();
    if (action === "Request changes") {
      expect(dialog().getByLabelText("Reason")).not.toHaveAttribute("readonly");
    }
    await user.click(place().getByRole("button", { name: busy }));
    expect(served.sent.map(({ version }) => version)).toEqual([3]);

    let notifications: HeldNotifications | undefined;
    try {
      notifications = holdNotifications();
      await act(async () => read.resolve());
      expect(notifications.held()).toBeGreaterThan(0);
      waits();
    } finally {
      notifications?.tell();
    }
    await press();
    await waitFor(() =>
      expect(served.recorded.map(({ state, version }) => ({ state, version }))).toEqual([
        { state: action === "Approve" ? "approved" : "changes_requested", version: 4 },
      ])
    );
  }
);

test("a request for changes names the version its dialog was opened on, and once a newer one is saved it keeps the reason for the next press", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  const { client } = open(served);
  await requestChanges(user, REASON);
  await save(served, client);
  await submitChanges(user);
  expect((await dialog().findByRole("alert")).textContent).toBe(NOTHING_RECORDED);
  expect(title().getAllByRole("alert")).toHaveLength(1);
  expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
  expect(served.recorded).toEqual([]);

  await submitChanges(user);
  await waitFor(() =>
    expect(served.recorded).toEqual([{ reason: REASON, state: "changes_requested", version: 4 }])
  );
  expect(served.sent.map(({ version }) => version)).toEqual([3, 4]);
});

test("a request for changes whose dialog was closed before a newer version refused it says so by the title and gives its reason back", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  const { client } = open(served, undefined, true);
  await requestChanges(user, REASON);
  const refusal = Promise.withResolvers<ArtifactReview>();
  answerVersionReviews().mockImplementation(() => refusal.promise);
  await submitChanges(user);
  await user.click(dialog().getByRole("button", { name: "Close" }));
  await save(served, client);
  await act(async () =>
    refusal.reject(new ApiError(409, { code: "REVIEW_VERSION_MOVED", error: MOVED }))
  );
  expect((await title().findByRole("alert")).textContent).toBe(NOTHING_RECORDED);
  expect(screen.queryByTestId("pending-writes")).toBeNull();
  await user.click(title().getByRole("button", { name: "Request changes" }));
  expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
});

for (const from of ["the title", "Pending changes"] as const) {
  test(`a Retry of an unanswered request for changes from ${from} after a reload names the version it was made on, and keeps its reason when a newer one refuses it`, async () => {
    const user = userEvent.setup();
    const served = dispatch();
    const { key } = await reloaded(served, async () => {
      await requestChanges(user, REASON);
      await submitChanges(user);
    });
    const at = from === "the title" ? title : corner;
    await user.click(await at().findByRole("button", { name: "Retry" }));
    if (from === "the title") {
      expect((await title().findByRole("alert")).textContent).toBe(NOTHING_RECORDED);
      await user.click(title().getByRole("button", { name: "Request changes" }));
      expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
    } else {
      await corner().findByText(`${CORNER_MOVED}: Change request on Design notes`);
      expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);
      expect(corner().queryByRole("button", { name: "Retry" })).toBeNull();
    }
    expect(served.sent).toEqual([
      { key, version: 3 },
      { key, version: 3 },
    ]);
    expect(served.recorded).toEqual([]);
  });
}

test("a refusal that a newer version caused does not say that nothing was recorded when an earlier try may have been", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  const before = open(served);
  await user.click(await title().findByRole("button", { name: "Approve" }));
  await waitFor(() => expect(served.sent).toHaveLength(1));
  const key = served.sent[0]?.key ?? "";
  const kept = { ...keptWriteOf(key), unseen: "elsewhere" };
  before.view.unmount();
  writesOf(before.client).clear();
  served.answers = "all";
  served.latest = 4;
  open(served, reloadWith(key, kept).client);
  await user.click(await title().findByRole("button", { name: "Retry" }));
  expect((await title().findByRole("alert")).textContent).toBe(MOVED);
});

test("a review of one of the documents of a request names the version the request names for it", async () => {
  const user = userEvent.setup();
  const served = dispatch([
    { artifact_id: "artifact-0", name: "spec.md", requested_version: 7, version: 7 },
    { artifact_id: "artifact-1", name: "Design notes", requested_version: 2, version: 2 },
  ]);
  open(served);
  await user.click(await title().findByRole("button", { name: "Approve" }));
  await waitFor(() => expect(served.sent.map(({ version }) => version)).toEqual([2]));
});

test("a review that an older build kept without a version goes out as that build made it, under its key", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  const before = open(served);
  await user.click(await title().findByRole("button", { name: "Approve" }));
  await waitFor(() => expect(served.sent).toHaveLength(1));
  const key = served.sent[0]?.key ?? "";
  const kept = {
    ...keptWriteOf(key),
    detail: null,
    kind: "write",
    request: {
      body: { state: "approved" },
      method: "POST",
      path: "/api/v1/artifacts/artifact-1/reviews",
    },
  };
  before.view.unmount();
  writesOf(before.client).clear();
  served.answers = "all";
  open(served, reloadWith(key, kept).client);
  await user.click(await title().findByRole("button", { name: "Retry" }));
  await title().findByRole("button", { name: "Approved v3" });
  expect(served.sent.at(-1)).toEqual({ key, version: undefined });
});
