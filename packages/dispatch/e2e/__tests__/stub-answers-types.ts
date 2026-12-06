// Compile-time checks for `e2e/stub/answers/` (plan section 5, rows T1-T8).
//
// Compiled by `bun run typecheck` (`e2e/tsconfig.json`, which `tsconfig.json` references) and ignored by Bun's
// test runner (no `.test.ts` or `.spec.ts` suffix). Each row holds one `// @ts-expect-error`
// directive, so typecheck fails if any check stops rejecting its invalid input.

import { defineBuilder } from "../stub/answers/answer";
import { issueCoverage } from "../stub/answers/builders/issues";
import { textWithTree } from "../stub/answers/trees";
import type {
  DocInventoryEntry,
  FixtureRowAnswers,
  FixtureServeItem,
  HttpInventoryEntry,
  LiveInventoryEntry,
} from "../stub/answers/types";

// T1: a builder's default with a field its closed shape does not hold.
export const t1ExcessField = defineBuilder(
  { route: "/api/v1/dashboard/builds", method: "GET", status: 200 },
  // @ts-expect-error extra field on closed DashboardBuilds shape
  { live: ["/assets/index.js"], serving: "/assets/index.js", unknownField: true }
);

// T2: a builder's default with a value of the wrong type.
export const t2WrongType = defineBuilder(
  { route: "/api/v1/dashboard/builds", method: "GET", status: 200 },
  // @ts-expect-error serving must be string, not number
  { live: ["/assets/index.js"], serving: 42 }
);

// T3: a builder's default without a required field (an ErrorBody with no `error`).
export const t3MissingRequired = defineBuilder(
  { route: "/api/v1/issues/{key}", method: "GET", status: 404 },
  // @ts-expect-error ErrorBody requires `error: string` beside `code`
  { code: "NOT_FOUND" }
);

// T4: a body of one route given to the builder of another route, or of another status.
export const t4WrongRouteBody = defineBuilder(
  { route: "/api/v1/issues/{key}", method: "GET", status: 404 },
  // @ts-expect-error DashboardBuilds body does not fit ErrorBody of GET /api/v1/issues/{key} 404
  { live: ["/assets/index.js"], serving: "/assets/index.js" }
);

// T5a: a `/auth/whoami` 200 that is not an `AuthenticatedUser` (`login` is a number).
export const t5aWhoamiSuccess = defineBuilder(
  { route: "/auth/whoami", method: "GET", status: 200 },
  // @ts-expect-error AuthenticatedUser.login must be string
  { kind: "user", login: 123, event_head: "0" }
);

// T5b: a `/auth/whoami` refusal whose `code` is not a string, against the exported `ErrorPayload`.
export const t5bWhoamiRefusal = defineBuilder(
  { route: "/auth/whoami", method: "GET", status: 503 },
  // @ts-expect-error ErrorPayload.code must be string
  { code: 503, error: "the event log's head could not be read" }
);

// T5c: a GitHub proxy pull request answer whose `state` is a number, against `github-rest.ts`.
export const t5cGithubPull = defineBuilder(
  { route: "/api/github/rest/repos/{owner}/{repo}/pulls/{number}", method: "GET", status: 200 },
  // @ts-expect-error GitHubReference.state must be string
  { state: 1, title: "Ship it" }
);

// T6: an object written by hand given where the fixture takes an entry.
declare function acceptFixtureAnswers(answers: FixtureRowAnswers): void;
const handWrittenEntry = {
  id: "hand-written",
  kind: "http" as const,
  state: "smoke",
  compare: [{ kind: "value" as const, pointer: "/login" }] as const,
  minted: [] as const,
  answer: () => ({
    kind: "http" as const,
    format: "json" as const,
    builder: "hand-written",
    route: "/auth/whoami" as const,
    method: "GET" as const,
    status: 200 as const,
    body: { kind: "user" as const, login: "alice", event_head: "0" },
  }),
  request: () => ({
    method: "GET" as const,
    path: "/auth/whoami",
    principal: { kind: "user" as const, login: "alice" },
  }),
};
// @ts-expect-error hand-written answer object lacks StubAnswer's private unique-symbol brand
const t6Entry: FixtureServeItem = handWrittenEntry;
acceptFixtureAnswers({ entries: [t6Entry] });

// Only HTTP requests have a hold/release control. Socket sequences remain supported.
declare const httpEntry: HttpInventoryEntry;
declare const liveEntry: LiveInventoryEntry;
declare const docEntry: DocInventoryEntry;
acceptFixtureAnswers({ entries: [{ hold: httpEntry }, { sequence: [liveEntry, liveEntry] }] });
// @ts-expect-error a live socket entry cannot be held
acceptFixtureAnswers({ entries: [{ hold: liveEntry }] });
// @ts-expect-error a document socket entry cannot be held
acceptFixtureAnswers({ entries: [{ hold: docEntry }] });

// T7-T8: a converted builder checks text-tree pairs inside nested arrays, not only at the root.
const requirement = {
  block_id: "requirement-1",
  ref: "dispatch://CORE-1/spec#b-requirement-1",
  checks: 0,
  plan_tasks: 0,
  gaps: [],
};
// @ts-expect-error a non-empty requirement text needs its text_tree
issueCoverage({ requirements: [{ ...requirement, text: "Needs a display tree" }] });
const emptyWithTree = {
  ...requirement,
  ...textWithTree("text", "readback-comment-body"),
  text: "" as const,
};
// @ts-expect-error an empty requirement text must not carry a text_tree
issueCoverage({ requirements: [emptyWithTree] });
issueCoverage({
  requirements: [{ ...requirement, ...textWithTree("text", "readback-comment-body") }],
});
