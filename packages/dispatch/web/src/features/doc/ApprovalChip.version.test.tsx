import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { Artifact, ArtifactReview } from "@legion/contracts";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressEachControlAtItsOwnPlace } from "../../__tests__/press-places";
import { keptWriteOf, reloadWith, signedInClient } from "../../__tests__/reloaded-write";
import { answerRoute, answerVersionReviews } from "../../__tests__/send-answers";
import { specFormRefusal, specFormRefusalBody } from "../../__tests__/spec-form-fixture";
import { ApiError, type WriteBounds } from "../../api/client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { NoTooltips } from "../issue-page/NoTooltips";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { ApprovalChip } from "./ApprovalChip";

pressEachControlAtItsOwnPlace();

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
const NOTHING_RECORDED = "Nothing was recorded, because a newer version of Design notes was saved.";
const READ_THEN_REVIEW = `${NOTHING_RECORDED} Read it, then review again.`;
const READ_THEN_REQUEST = `${NOTHING_RECORDED} Close this dialog and read it, then request changes again. Your reason is kept.`;
const CORNER_MOVED = "Not saved because a newer version of the document was saved";

type Documents = NonNullable<Artifact["approval"]>["documents"];
type Body = { readonly state: string; readonly reason?: string | null };

interface Sent {
  readonly key: string | undefined;
  readonly version: number | undefined;
}

function approvalState(
  review: { readonly state: string; readonly version: number } | undefined,
  latest: number
): NonNullable<Artifact["approval"]>["state"] {
  if (review === undefined) return "awaiting";
  if (review.state === "changes_requested") return "changes_requested";
  return review.version === latest ? "approved" : "stale";
}

function dispatch(documents?: Documents) {
  const recorded: { reason?: string | null; state: string; version: number }[] = [];
  const sent: Sent[] = [];
  const served = {
    answers: "none" as "all" | "forbidden" | "form" | "held" | "none" | "recorded" | "stopped",
    held: [] as ReturnType<typeof Promise.withResolvers<void>>[],
    latest: documents?.find(({ artifact_id }) => artifact_id === "artifact-1")?.version ?? 3,
    read: undefined as Promise<void> | undefined,
    recorded,
    sent,
    document: (): Artifact => ({
      approval: {
        carries_version: null,
        documents,
        latest_version: served.latest,
        state: approvalState(recorded.at(-1), served.latest),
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
  const review = async (version: number | undefined, input: Body, bounds: WriteBounds) => {
    sent.push({ key: bounds.key, version });
    if (served.answers === "none") return new Promise<ArtifactReview>(() => {});
    if (served.answers === "stopped") throw new SendStoppedError();
    if (served.answers === "forbidden") {
      throw new ApiError(403, { code: "FORBIDDEN", error: "only a member reviews this" });
    }
    if (served.answers === "form") throw specFormRefusal();
    if (served.answers === "recorded") return {} as ArtifactReview;
    if (served.answers === "held") {
      const answer = Promise.withResolvers<void>();
      served.held.push(answer);
      await answer.promise;
    }
    if (version !== undefined && version !== served.latest) {
      throw new ApiError(409, { code: "REVIEW_VERSION_MOVED", error: MOVED });
    }
    recorded.push({ ...input, version: served.latest });
    return {} as ArtifactReview;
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
      <div data-latest={data?.approval?.latest_version} data-testid="title">
        {data === undefined ? null : (
          <ApprovalChip artifact={data} read={["artifact", "artifact-1"]} variant="header" />
        )}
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

const pageShows = (version: number) =>
  waitFor(() =>
    expect(screen.getByTestId("title")).toHaveAttribute("data-latest", String(version))
  );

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

const approve = async (user: UserEvent) =>
  user.click(await title().findByRole("button", { name: "Approve" }));

const retry = async (user: UserEvent, at: typeof title) =>
  user.click(await at().findByRole("button", { name: "Retry" }));

function reload(
  served: Dispatch,
  before: ReturnType<typeof open>,
  key: string,
  kept = keptWriteOf(key)
) {
  before.view.unmount();
  writesOf(before.client).clear();
  return open(served, reloadWith(key, kept).client);
}

function reloadTab(served: Dispatch, before: ReturnType<typeof open>) {
  const kept = writesOf(before.client)
    .rows()
    .map(({ key }) => [key, JSON.stringify(keptWriteOf(key))] as const);
  before.view.unmount();
  writesOf(before.client).clear();
  for (const [key, write] of kept) window.sessionStorage.setItem(`dispatch.write:${key}`, write);
  const client = signedInClient();
  writesOf(client).resume("alice");
  return open(served, client);
}

async function unanswered(served: Dispatch, press: () => Promise<void>) {
  const before = open(served);
  await press();
  await waitFor(() => expect(served.sent).toHaveLength(1));
  return { before, key: served.sent[0]?.key ?? "" };
}

async function saidInBothPlaces(row: string): Promise<void> {
  expect((await title().findByRole("alert")).textContent).toBe(READ_THEN_REVIEW);
  expect(title().queryByRole("button", { name: "Retry" })).toBeNull();
  corner().getByText(`${CORNER_MOVED}: ${row} on Design notes`);
  expect(corner().getAllByRole("listitem")).toHaveLength(1);
  expect(corner().queryByRole("button", { name: "Retry" })).toBeNull();
}

async function saidOnRefusal(action: "Approve" | "Request changes"): Promise<void> {
  const [at, words] =
    action === "Approve" ? [title(), READ_THEN_REVIEW] : [dialog(), READ_THEN_REQUEST];
  expect((await at.findByRole("alert")).textContent).toBe(words);
}

for (const from of ["the title", "Pending changes"] as const) {
  for (const reloads of [false, true]) {
    test(`a Retry of an unanswered Approve from ${from}${reloads ? " after a reload" : ""} names the version that was approved, and once a newer one is saved it approves nothing and says so until a later review is recorded`, async () => {
      const user = userEvent.setup();
      const served = dispatch();
      if (!reloads) served.answers = "stopped";
      const { before, key } = await unanswered(served, () => approve(user));
      served.latest = 4;
      served.answers = "all";
      if (reloads) reload(served, before, key);
      else await act(() => before.client.invalidateQueries());
      await pageShows(4);

      await retry(user, from === "the title" ? title : corner);
      await waitFor(() => expect(served.sent).toHaveLength(2));
      await saidInBothPlaces("Approval");
      expect(served.sent).toEqual([
        { key, version: 3 },
        { key, version: 3 },
      ]);
      expect(served.recorded).toEqual([]);

      await approve(user);
      await title().findByRole("button", { name: "Approved v4" });
      expect(served.recorded).toEqual([{ state: "approved", version: 4 }]);
      expect(title().queryByRole("alert")).toBeNull();
      expect(screen.queryByTestId("pending-writes")).toBeNull();
    });
  }

  test(`a Retry of an unanswered request for changes from ${from} after a reload names the version it was made on, and keeps its reason when a newer one refuses it`, async () => {
    const user = userEvent.setup();
    const served = dispatch();
    const { before, key } = await unanswered(served, async () => {
      await requestChanges(user, REASON);
      await submitChanges(user);
    });
    served.latest = 4;
    served.answers = "all";
    reload(served, before, key);
    await pageShows(4);

    await retry(user, from === "the title" ? title : corner);
    await waitFor(() => expect(served.sent).toHaveLength(2));
    await saidInBothPlaces("Change request");
    expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);
    await user.click(title().getByRole("button", { name: "Request changes" }));
    expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
    expect(served.sent).toEqual([
      { key, version: 3 },
      { key, version: 3 },
    ]);
    expect(served.recorded).toEqual([]);
  });
}

test("Approve on a page that has not drawn a newer version yet approves nothing, also when it is pressed again too early, and reads the document again", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  open(served);
  await pageShows(3);
  served.latest = 4;
  const read = Promise.withResolvers<void>();
  served.read = read.promise;
  await approve(user);
  await saidInBothPlaces("Approval");
  await approve(user);
  await waitFor(() => expect(served.sent.map(({ version }) => version)).toEqual([3, 3]));
  await saidInBothPlaces("Approval");
  expect(served.recorded).toEqual([]);

  await act(async () => read.resolve());
  await pageShows(4);
  await approve(user);
  await title().findByRole("button", { name: "Approved v4" });
  expect(served.sent.map(({ version }) => version)).toEqual([3, 3, 4]);
});

test.each(["Approve", "Request changes"] as const)(
  "%s from the keyboard that a newer version refuses keeps the focus where the reader pressed, before and after the document is read again",
  async (action) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const served = dispatch();
    served.answers = "all";
    open(served);
    await pageShows(3);
    served.latest = 4;
    const read = Promise.withResolvers<void>();
    served.read = read.promise;
    try {
      if (action === "Request changes") await requestChanges(user, REASON);
      const button = (action === "Approve" ? title() : dialog()).getByRole("button", {
        name: action,
      });
      act(() => button.focus());
      await user.keyboard("{Enter}");
      await saidOnRefusal(action);
      await afterFrameAndTasks();
      expect(button).toHaveFocus();
      await act(async () => read.resolve());
      await pageShows(4);
      await afterFrameAndTasks();
      expect(button).toHaveFocus();
    } finally {
      stopFocusFixup();
    }
  }
);

test("a request for changes names the version its dialog was opened on until the dialog is opened again, and a newer version keeps its reason", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  const { client } = open(served);
  await requestChanges(user, REASON);
  await save(served, client);
  for (const sent of [[3], [3, 3]]) {
    await submitChanges(user);
    await waitFor(() => expect(served.sent.map(({ version }) => version)).toEqual(sent));
    expect((await dialog().findByRole("alert")).textContent).toBe(READ_THEN_REQUEST);
    expect(title().queryByRole("alert", { hidden: true })).toBeNull();
    expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
  }
  expect(served.recorded).toEqual([]);

  await user.click(dialog().getByRole("button", { name: "Cancel" }));
  await saidInBothPlaces("Change request");
  await user.click(title().getByRole("button", { name: "Request changes" }));
  expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
  expect(dialog().queryByRole("alert")).toBeNull();
  await submitChanges(user);
  await waitFor(() =>
    expect(served.recorded).toEqual([{ reason: REASON, state: "changes_requested", version: 4 }])
  );
  expect(served.sent.map(({ version }) => version)).toEqual([3, 3, 4]);
  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
  expect(title().queryByRole("alert")).toBeNull();
});

test("a request for changes whose dialog was closed before a newer version refused it says so by the title and gives its reason back", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "held";
  const { client } = open(served, undefined, true);
  await requestChanges(user, REASON);
  await submitChanges(user);
  await user.click(dialog().getByRole("button", { name: "Close" }));
  await save(served, client);
  await act(async () => served.held[0]?.resolve());
  await saidInBothPlaces("Change request");
  await user.click(title().getByRole("button", { name: "Request changes" }));
  expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
  expect(dialog().queryByRole("alert")).toBeNull();
});

test("the written reason of a refused request for changes outlasts an Approve that is out when its Retry is refused, and goes once that Approve is recorded", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "stopped";
  const { client } = open(served);
  await requestChanges(user, REASON);
  await submitChanges(user);
  await dialog().findByRole("alert");
  await user.click(dialog().getByRole("button", { name: "Cancel" }));
  await save(served, client);
  served.answers = "held";
  await retry(user, corner);
  await waitFor(() => expect(served.held).toHaveLength(1));
  await approve(user);
  await waitFor(() => expect(served.held).toHaveLength(2));
  expect(served.sent.map(({ version }) => version)).toEqual([3, 3, 4]);

  await act(async () => served.held[0]?.resolve());
  await corner().findByText(`${CORNER_MOVED}: Change request on Design notes`);
  expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);

  await act(async () => served.held[1]?.resolve());
  await title().findByRole("button", { name: "Approved v4" });
  expect(screen.queryByTestId("pending-writes")).toBeNull();
});

test("the written reason of a refused request for changes is still there after a reload, and Discard ends it by the title too", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  const before = open(served);
  await requestChanges(user, REASON);
  await save(served, before.client);
  await submitChanges(user);
  await dialog().findByRole("alert");
  reload(served, before, served.sent[0]?.key ?? "");
  await pageShows(4);

  await saidInBothPlaces("Change request");
  expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);
  await user.click(title().getByRole("button", { name: "Request changes" }));
  expect(dialog().getByLabelText("Reason")).toHaveValue(REASON);
  await user.click(dialog().getByRole("button", { name: "Cancel" }));

  await user.click(corner().getByRole("button", { name: "Discard" }));
  expect(screen.queryByTestId("pending-writes")).toBeNull();
  expect(title().queryByRole("alert")).toBeNull();
  await user.click(title().getByRole("button", { name: "Request changes" }));
  expect(dialog().getByLabelText("Reason")).toHaveValue("");
});

for (const reloads of [false, true]) {
  test(`an earlier review that Dispatch confirms later${reloads ? ", after a reload while its Retry was out," : ""} leaves the reason of a refused request for changes in Pending changes`, async () => {
    const user = userEvent.setup();
    const served = dispatch();
    served.answers = "stopped";
    const before = open(served);
    await approve(user);
    await corner().findByRole("button", { name: "Retry" });
    served.answers = "all";
    await save(served, before.client);
    await requestChanges(user, REASON);
    await save(served, before.client);
    await submitChanges(user);
    await dialog().findByRole("alert");
    await user.click(dialog().getByRole("button", { name: "Cancel" }));

    served.answers = reloads ? "none" : "recorded";
    await retry(user, corner);
    await waitFor(() => expect(served.sent).toHaveLength(3));
    if (reloads) {
      served.answers = "recorded";
      reloadTab(served, before);
      await waitFor(() => expect(served.sent).toHaveLength(4));
    }
    await waitFor(() => expect(corner().getAllByRole("listitem")).toHaveLength(1));
    expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);
    expect(new Set(served.sent.map(({ key }) => key)).size).toBe(2);
  });
}

for (const state of ["approved", "changes_requested"] as const) {
  test(`a review of the newer version recorded elsewhere (${state}) takes the title's word of a refused one away until the document waits again, and Pending changes keeps it`, async () => {
    const user = userEvent.setup();
    const served = dispatch();
    served.answers = "all";
    const { client } = open(served);
    await requestChanges(user, REASON);
    await save(served, client);
    await submitChanges(user);
    await dialog().findByRole("alert");
    await user.click(dialog().getByRole("button", { name: "Cancel" }));
    await saidInBothPlaces("Change request");

    served.recorded.push({ state, version: 4 });
    await act(() => client.invalidateQueries());
    await title().findByRole("button", {
      name: state === "approved" ? "Approved v4" : "Changes requested",
    });
    expect(title().queryByRole("alert")).toBeNull();
    expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);

    await save(served, client);
    await saidInBothPlaces("Change request");
  });
}

test("a refusal that arrives after a later Approve was recorded says nothing beside the title, and Pending changes keeps its reason", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "stopped";
  const { client } = open(served);
  await requestChanges(user, REASON);
  await submitChanges(user);
  await dialog().findByRole("alert");
  await user.click(dialog().getByRole("button", { name: "Cancel" }));
  await save(served, client);
  served.answers = "held";
  await retry(user, corner);
  await waitFor(() => expect(served.held).toHaveLength(1));
  await approve(user);
  await waitFor(() => expect(served.held).toHaveLength(2));
  await act(async () => served.held[1]?.resolve());
  await title().findByRole("button", { name: "Approved v4" });

  await act(async () => served.held[0]?.resolve());
  await corner().findByText(`${CORNER_MOVED}: Change request on Design notes`);
  expect(corner().getByRole("note", { name: "Your text:" }).textContent).toBe(REASON);
  expect(title().queryByRole("alert")).toBeNull();
});

test("Request changes opens with the findings on the form of the spec and with the reason of a refused request for changes", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  const { client } = open(served);
  await requestChanges(user, REASON);
  await save(served, client);
  await submitChanges(user);
  await dialog().findByRole("alert");
  await user.click(dialog().getByRole("button", { name: "Cancel" }));
  served.answers = "form";
  await approve(user);
  await waitFor(() =>
    expect(title().getByRole("alert").textContent).toBe(specFormRefusalBody.error)
  );

  await user.click(title().getByRole("button", { name: "Request changes" }));
  expect(dialog().getByLabelText("Reason")).toHaveValue(
    `${specFormRefusalBody.changes_reason}\n\n${REASON}`
  );
});

test("a sign-out that lets go of a refused review reads nothing again", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "all";
  const { client } = open(served);
  await pageShows(3);
  served.latest = 4;
  await approve(user);
  await saidInBothPlaces("Approval");
  const reads = spyOn(client, "invalidateQueries");
  try {
    act(() => writesOf(client).dropLogin("alice"));
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(reads).not.toHaveBeenCalled();
  } finally {
    reads.mockRestore();
  }
});

test("a Retry from Pending changes that Dispatch refuses for another reason takes the title's word that the review is not confirmed away", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  served.answers = "stopped";
  open(served);
  await approve(user);
  await title().findByText(/^Dispatch has not confirmed your review/u);
  served.answers = "forbidden";
  await retry(user, corner);
  await corner().findByText(/^Not saved: Approval on Design notes/u);
  expect(title().queryByText(/^Dispatch has not confirmed your review/u)).toBeNull();
});

test("a refusal that a newer version caused does not say that nothing was recorded when an earlier try may have been", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  const { before, key } = await unanswered(served, () => approve(user));
  served.answers = "all";
  served.latest = 4;
  reload(served, before, key, { ...keptWriteOf(key), unseen: "elsewhere" });
  await retry(user, title);
  expect((await title().findByRole("alert")).textContent).toBe(
    "Dispatch has not confirmed your review: it may have been made. A newer version of Design notes was saved. Read it, then review again."
  );
  corner().getByText(
    `Not confirmed: Approval on Design notes — it may have been made. Dispatch's last answer: "${MOVED}".`
  );
  expect(corner().queryByRole("button", { name: "Retry" })).toBeNull();
});

test("a review of one of the documents of a request names the version the request names for it", async () => {
  const user = userEvent.setup();
  const served = dispatch([
    { artifact_id: "artifact-0", name: "spec.md", requested_version: 7, version: 7 },
    { artifact_id: "artifact-1", name: "Design notes", requested_version: 2, version: 2 },
  ]);
  served.answers = "all";
  open(served);
  await approve(user);
  await title().findByRole("button", { name: "Approved v2" });
  expect(served.recorded).toEqual([{ state: "approved", version: 2 }]);
});

test("a review that an older build kept without a version goes out as that build made it, under its key", async () => {
  const user = userEvent.setup();
  const served = dispatch();
  const { before, key } = await unanswered(served, () => approve(user));
  served.answers = "all";
  reload(served, before, key, {
    ...keptWriteOf(key),
    detail: null,
    kind: "write",
    request: {
      body: { state: "approved" },
      method: "POST",
      path: "/api/v1/artifacts/artifact-1/reviews",
    },
  });
  await retry(user, title);
  await title().findByRole("button", { name: "Approved v3" });
  expect(served.sent.at(-1)).toEqual({ key, version: undefined });
});
