import { afterEach, expect, type Mock, spyOn, test } from "bun:test";
import type { DecisionEntry } from "@legion/contracts";
import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { closePage, keptBeforeReload, reload } from "../../__tests__/reloaded-write";
import { answerRoute } from "../../__tests__/send-answers";
import { api, type WriteBounds } from "../../api/client";
import { withEntries } from "../issue/decision-entries";
import { KEPT_SEND_RESUME_MS } from "../writes/write-storage";
import { DECISION_ACT_WORDS } from "./decision-card-words";
import { decision, KEY } from "./decision-fixture";
import "./earlier-keep-write";

type EarlierRoute = (body: unknown, bounds: WriteBounds) => Promise<unknown>;
type KeepRoute = (
  issue: string,
  block: string,
  body: unknown,
  bounds: WriteBounds
) => Promise<unknown>;

const LABEL = "Keep Store notices in a table";
const EARLIER_PATH = "/api/v1/artifacts/artifact-1/blocks/d%201/keep";

let decisions: Mock<typeof api.getIssueDecisions> | undefined;

afterEach(() => {
  closePage();
  decisions?.mockRestore();
});

function entry(documentId: string, partial: Partial<DecisionEntry> = {}): DecisionEntry {
  const read = { decisions: [decision("d 1")], document: null, open_questions: [] };
  const [made] = withEntries(read, KEY).entries ?? [];
  if (made === undefined) throw new Error("the fixture made no entry");
  const ref = `dispatch://${KEY}/artifact/${documentId}`;
  return {
    ...made,
    document: { artifact_id: documentId, block: `${documentId}#d 1`, block_id: "d 1", ref },
    ref: `${ref}#b-d%201`,
    ...partial,
  };
}

async function reloaded(entries: DecisionEntry[], pressedAgo = 1_000) {
  const earlier = answerRoute<EarlierRoute>("POST", EARLIER_PATH).mockImplementation(
    () => new Promise(() => {})
  );
  const { key, kept } = await keptBeforeReload({
    issue: KEY,
    label: LABEL,
    request: { body: { text_sha256: "sha256:d 1" }, method: "POST", path: EARLIER_PATH },
    subject: "artifact-1",
  });
  earlier.mockClear();
  const read = spyOn(api, "getIssueDecisions").mockResolvedValue({
    decisions: [],
    document: null,
    entries,
    open_questions: [],
  });
  decisions = read;
  const keep = answerRoute<KeepRoute>("PUT", "/api/v2/issues/*/decisions/*/state");
  reload(key, kept, pressedAgo);
  return { earlier, keep, key, read };
}

async function rowGone(): Promise<void> {
  await waitFor(() => expect(screen.queryByTestId("pending-writes")).toBeNull());
}

test("a Keep that the earlier page kept is made once, at the address of its issue, under a new key", async () => {
  const { earlier, keep, key } = await reloaded([entry("artifact-1")]);

  await waitFor(() => expect(keep).toHaveBeenCalledTimes(1));
  const [issue, block, body, bounds] = keep.mock.calls[0] ?? [];
  expect({ block, body, issue }).toEqual({
    block: "d 1",
    body: { state: "kept", text_sha256: "sha256:d 1" },
    issue: KEY,
  });
  expect(bounds?.key).toBeString();
  expect(bounds?.key).not.toBe(key);
  await rowGone();
  expect(keep).toHaveBeenCalledTimes(1);
  expect(earlier).not.toHaveBeenCalled();
});

test("a Keep that arrived without its answer is not sent again", async () => {
  const { earlier, keep, read } = await reloaded([entry("artifact-1", { waiting_review: false })]);

  await waitFor(() => expect(read).toHaveBeenCalledTimes(1));
  await rowGone();
  expect(keep).not.toHaveBeenCalled();
  expect(earlier).not.toHaveBeenCalled();
});

test("an earlier Keep is not sent where another document holds the same id, and its row says why", async () => {
  const { earlier, keep } = await reloaded([entry("artifact-0"), entry("artifact-1")]);

  const row = await screen.findByRole("listitem");
  await waitFor(() =>
    expect(row.textContent).toContain(`Not saved: ${LABEL} — ${DECISION_ACT_WORDS.keep_same_id}`)
  );
  expect(keep).not.toHaveBeenCalled();
  expect(earlier).not.toHaveBeenCalled();
});

test("a Keep of long ago waits for Retry, and goes under a new key then", async () => {
  const { keep, key, read } = await reloaded([entry("artifact-1")], KEPT_SEND_RESUME_MS + 1_000);

  const row = await screen.findByRole("listitem");
  expect(row.textContent).toContain(`Not confirmed: ${LABEL} — it may have been saved.`);
  expect(read).not.toHaveBeenCalled();
  expect(keep).not.toHaveBeenCalled();

  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(keep).toHaveBeenCalledTimes(1));
  expect(keep.mock.calls[0]?.[3]?.key).not.toBe(key);
  await rowGone();
});
