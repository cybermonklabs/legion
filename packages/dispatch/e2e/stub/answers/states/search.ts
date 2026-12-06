/** States of `e2e/search.stub.e2e.ts`.
 *
 *  `search` is the file's own fixture (`search.ts#seedSearchFixture`, through the API): three
 *  issues, the first with a spec holding the term, a comment holding it on the second and a
 *  session's message on the third. `search-phone` adds an answered ask on the first issue whose
 *  answer runs past its three-line clamp, then searches for the term as the reader and waits for
 *  that search's record, which the server stores after it answers
 *  (`packages/envoy/internal/dispatch/api/search_opened_hits.go`'s header comment): the phone row
 *  opens the comment hit from it. `search-group` is one issue whose title holds its row's word.
 *
 *  A search reads what the server has indexed, so each state searches until its hits are there. */
import { defineState, type StateHarness } from "../types";

/** The term every row of the fixture searches for, as `search.ts#searchTerm` writes it. */
const SEARCH_TERM = "astrolabe";
/** The first issue's spec, as `search.ts#searchSpec` writes it. */
const SEARCH_SPEC = "# Instruments\n\nThe astrolabe measures altitude. Every astrolabe is brass.\n";
/** The session that writes the fixture's message and ask, as `search.ts#searchSession`. */
const searchSession = {
  actor: { kind: "session" as const, id: "e2e-search" },
  as: "agent" as const,
};

/** Searches for `query` as the reader, keywords only as the palette first asks, until the answer
 *  holds `total` hits, and answers the id its record is stored under. */
async function searchUntil(
  api: StateHarness["api"],
  query: string,
  total: number
): Promise<string> {
  const url = new URL("/api/v1/search/results", api.baseUrl);
  url.searchParams.set("q", query);
  url.searchParams.set("keywords_only", "true");
  const deadline = Date.now() + 10_000;
  for (;;) {
    const response = await fetch(url, { headers: await api.userHeaders("alice") });
    if (response.ok) {
      const answer = (await response.json()) as { total: number; search_id?: string };
      if (answer.total === total && answer.search_id !== undefined) return answer.search_id;
    }
    if (Date.now() > deadline) {
      throw new Error(`a search for ${query} never answered ${total} hits`);
    }
    await Bun.sleep(100);
  }
}

/** Waits for the record of the search `searchId` names, stored after the search answered. */
async function storedRecord(api: StateHarness["api"], searchId: string): Promise<void> {
  const deadline = Date.now() + 10_000;
  for (;;) {
    const url = new URL("/api/v1/search-records", api.baseUrl);
    url.searchParams.set("from", new Date(Date.now() - 3_600_000).toISOString());
    url.searchParams.set("to", new Date(Date.now() + 3_600_000).toISOString());
    const response = await fetch(url, { headers: await api.userHeaders("alice") });
    if (response.ok) {
      const page = (await response.json()) as { items: readonly { id: string }[] | null };
      if ((page.items ?? []).some((record) => record.id === searchId)) return;
    }
    if (Date.now() > deadline) throw new Error(`search record ${searchId} was never stored`);
    await Bun.sleep(100);
  }
}

/** The fixture of `search.ts#seedSearchFixture`. */
async function seedSearchFixture(api: StateHarness["api"]) {
  await api.createProject({ key: "CORE", name: "Core" });
  const firstIssue = await api.createIssue({
    project: "CORE",
    spec: SEARCH_SPEC,
    title: "Navigation instruments",
  });
  const secondIssue = await api.createIssue({ project: "CORE", title: "Other work" });
  const comment = await api.createComment(secondIssue.key, {
    body: "Move the astrolabe diagram.",
  });
  const thirdIssue = await api.createIssue({ project: "CORE", title: "Unrelated" });
  await api.createMessage(thirdIssue.key, { body: "No instruments here." }, searchSession);
  return {
    firstIssueKey: firstIssue.key,
    specId: firstIssue.primary_artifact_id,
    commentIssueKey: secondIssue.key,
    commentSpecId: secondIssue.primary_artifact_id,
    commentId: comment.id,
  };
}

export interface SearchScene {
  readonly commentID: string;
  readonly commentIssueKey: string;
  readonly firstIssueKey: string;
  readonly hits: number;
  readonly missing: string;
}

export const searchState = defineState({
  id: "search",
  fixed: {
    firstIssueKey: "CORE-1",
    specId: "a2f970b3-7f19-4f59-baff-6b2110059fa1",
    commentIssueKey: "CORE-2",
    commentId: "28767184-65b0-44cf-9c54-5cc495ee752b",
  },
  scene: (ids): SearchScene => ({
    commentID: ids.commentId,
    commentIssueKey: ids.commentIssueKey,
    firstIssueKey: ids.firstIssueKey,
    hits: 3,
    missing: "zzqqxx",
  }),
  make: async ({ api }) => {
    const { commentSpecId: _commentSpecId, ...fixture } = await seedSearchFixture(api);
    await searchUntil(api, SEARCH_TERM, 3);
    return fixture;
  },
});

export interface SearchPhoneScene {
  readonly commentID: string;
  readonly commentIssueKey: string;
  readonly firstIssueKey: string;
}

/** The ask's answer, past its three-line clamp. It holds the term twice, so the ask's text holds it
 *  three times and its hit scores above the first issue's spec, which holds it twice. At one score
 *  the two hits would tie on recency too, since both read their one issue's `updated_at`, and the
 *  search's last key, their random ids, would order them anew each run
 *  (`packages/envoy/internal/dispatch/api/search.go#searchPageAndTailReading`). */
const LONG_ANSWER =
  "Keep the astrolabe on the chart table during every crossing, and recalibrate its rete against the meridian at local noon whenever the sky is clear enough to take a clean sighting. Log each reading beside the dead-reckoning position in the ship's book, note the observer and the serial number of the astrolabe, and send any drift larger than half a degree to the instrument maker before the next voyage leaves port.";

export const searchPhoneState = defineState({
  id: "search-phone",
  fixed: {
    firstIssueKey: "CORE-1",
    specId: "96680352-7770-47bd-8862-1e12a42fa714",
    commentIssueKey: "CORE-2",
    commentSpecId: "7d029db6-d75d-4d5a-b9c6-951d673f1f75",
    commentId: "c39a6eae-1a7b-4a2c-b093-8f13a3bff736",
    askId: "4a3ec4fc-fb37-4ea4-b000-dc10b6e13e7a",
    searchRecordId: "b6b0f1a9-27bf-4e54-82cc-03b7a63b32a1",
  },
  scene: (ids): SearchPhoneScene => ({
    commentID: ids.commentId,
    commentIssueKey: ids.commentIssueKey,
    firstIssueKey: ids.firstIssueKey,
  }),
  make: async ({ api }) => {
    const fixture = await seedSearchFixture(api);
    const ask = await api.createAsk(
      fixture.firstIssueKey,
      {
        options: [{ label: "On the chart table" }, { label: "In the captain's cabin" }],
        question: "Where does the astrolabe live between voyages?",
      },
      searchSession
    );
    await api.answerAsk(ask.id, {
      expected_edited_at: null,
      selected: ["On the chart table"],
      text: LONG_ANSWER,
    });
    const searchRecordId = await searchUntil(api, SEARCH_TERM, 4);
    await storedRecord(api, searchRecordId);
    return { ...fixture, askId: ask.id, searchRecordId };
  },
});

export interface SearchGroupScene {
  readonly issue: string;
}

export const searchGroupState = defineState({
  id: "search-group",
  fixed: { issue: "CORE-1" },
  scene: (ids): SearchGroupScene => ({ issue: ids.issue }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Conversation view" });
    await searchUntil(api, "conversation", 1);
    return { issue: issue.key };
  },
});
