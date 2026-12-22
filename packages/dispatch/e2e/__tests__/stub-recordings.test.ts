/** Every committed recording of the stubbed layer, held to the generated contract.
 *
 *  dispatch://INFRA-1406's generated types make a response shape a compiler reads, so a shape
 *  that changes breaks the client in the same commit. A recording is not code: its bodies are
 *  JSON in a file nothing compiles, so a changed shape would leave every recording stale and
 *  every stubbed row green until the nightly re-records. This test is what closes that window -
 *  it runs in every merge group whose change touches packages/dispatch, and the drift fails
 *  before the commit that causes it merges rather than hours later.
 *
 *  What it refuses, per entry: a path that matches no route of
 *  `packages/contracts/schemas/dispatch-openapi.json` (or, under `/api/v2/`, of
 *  `dispatch-openapi-v2.json`, which holds the one Inbox read), a method that route does not take, a
 *  status that operation does not declare, a JSON body that fails that status's schema, and a
 *  200 that answers a stored text without the display tree the contract declares beside it, or
 *  with a tree that holds nothing to draw. An event carries its trees in a map of its own, keyed
 *  by the path of the text each was read from rather than in a property beside that text, so a
 *  200 that answers a list of events is read a second way: every text an event's payload holds
 *  is demanded under the path that map keys it by.
 *
 *  The GitHub proxy (`/api/github/rest/...`) is no route of that document: it forwards GitHub's
 *  own answer. Its entries are held to the proxy's contract instead -
 *  `packages/envoy/internal/dispatch/githubapi/testdata/proxy-contract.json`, which a Go test of
 *  that package holds to the proxy's own declarations: its prefix, the paths it forwards, the
 *  query a workflow-runs read may carry, its error codes and the fields it trims a workflow-runs
 *  answer to - and to the shapes the dashboard reads of each other answer
 *  (`web/src/features/issue/GitHubLink.tsx`, `web/src/features/refs/Unfurl.tsx`).
 *
 *  Those last ones are what keep the stubbed rows reading Go's tree. The dashboard asks for the
 *  trees on every request it makes, and draws one wherever it is given one; where it is given
 *  none it parses the markdown itself, which is the fallback a rolling deploy needs and which
 *  every row recorded against a server that sends no tree would silently be proving instead.
 *  A recording is the whole server those rows see, so a tree missing from one is a row that
 *  reads the browser's parse while its spec says it reads the server's.
 *
 *  The schema is reached by a JSON pointer into the document itself, never copied out of it: a
 *  response schema is almost always a `$ref` into `components`, and a copy would carry the
 *  reference without the components it points at.
 */

import { beforeAll, describe, expect, test } from "bun:test";
import { readFileSync, writeFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import {
  AskResolutionSchema,
  CheckStateChangedEventPayloadSchema,
  type DispatchEvent,
  issueClaimEventPayloadFields,
} from "@legion/contracts";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { Ajv2020, type ValidateFunction } from "ajv/dist/2020";

import {
  pairField,
  TREE_HOLDERS,
  TREE_PAIR_KINDS,
  TREE_PAIRS,
} from "../../web/src/__tests__/tree-pairs";
import { recordedOrigin } from "../stub/origin";
import { bodyUnread, type Har, type HarEntry } from "../stub/recording";
import {
  familyOf,
  recordingFamily,
  recordingsDirectory,
  recordingsUnder,
} from "../stub/recordings";

interface OpenApiDocument {
  components?: { schemas?: Record<string, unknown> };
  paths: Record<string, Record<string, OpenApiOperation | undefined> | undefined>;
}

interface OpenApiOperation {
  responses?: Record<string, { content?: Record<string, { schema?: unknown } | undefined> }>;
}

const documentPath = fileURLToPath(
  new URL("../../../contracts/schemas/dispatch-openapi.json", import.meta.url)
);
const document = JSON.parse(readFileSync(documentPath, "utf8")) as OpenApiDocument;
const v2DocumentPath = fileURLToPath(
  new URL("../../../contracts/schemas/dispatch-openapi-v2.json", import.meta.url)
);
const v2Document = JSON.parse(readFileSync(v2DocumentPath, "utf8")) as OpenApiDocument;

/** One generated document a recorded `/api` path is held to, with the ids it is registered under:
 *  `id` as generated, `trees` with the display-tree demand added (`demandingTrees`). Each is
 *  registered apart, so every `$ref` resolves into its own components. */
interface Contract {
  readonly document: OpenApiDocument;
  readonly id: string;
  readonly trees: string;
}

const v1Contract: Contract = { document, id: "dispatch", trees: "trees" };
const v2Contract: Contract = { document: v2Document, id: "dispatch-v2", trees: "trees-v2" };

const recordings = recordingsDirectory();

/** Every committed recording, by its path relative to that directory. */
const files = recordingsUnder(recordings);

/** The two documents' routes with their segments, split once. `routeOf` runs for every entry of
 *  every recording - thousands over some three hundred and fifty routes - and splitting the table inside
 *  it cost 424 ms of this test's run against 67 ms with the split hoisted. The two documents'
 *  routes never meet: v1's start `/api/v1/` and v2's `/api/v2/`. */
const routeTable = [v1Contract, v2Contract].flatMap((contract) =>
  Object.keys(contract.document.paths).map((route) => ({
    contract,
    route,
    segments: route.split("/"),
  }))
);

/** The templated route that `path` is an instance of, with the document declaring it, or
 *  undefined where none is. A route's `{name}` segment takes one path segment, which is what the
 *  Go route table writes and what the generator copies. The route with the most literal segments
 *  wins, so a path that two routes match is read as the more specific one's. */
function routeOf(path: string): { contract: Contract; route: string } | undefined {
  const wanted = path.split("/");
  let best: { contract: Contract; route: string } | undefined;
  let bestLiterals = -1;
  for (const { contract, route, segments } of routeTable) {
    if (segments.length !== wanted.length) continue;
    let literals = 0;
    let matches = true;
    for (const [index, segment] of segments.entries()) {
      if (segment.startsWith("{") && segment.endsWith("}")) continue;
      if (segment !== wanted[index]) {
        matches = false;
        break;
      }
      literals += 1;
    }
    if (matches && literals > bestLiterals) {
      best = { contract, route };
      bestLiterals = literals;
    }
  }
  return best;
}

/** One step of a JSON pointer, escaped as RFC 6901 writes it. */
function step(name: string): string {
  return name.replaceAll("~", "~0").replaceAll("/", "~1");
}

/** The pointer at one operation's response schema inside the document registered as `root`. Two
 *  describes below read the same schema under two registrations, so the pointer is written once:
 *  a second spelling of it would fail as "the contract holds no schema" rather than as a typo. */
function schemaPointer(root: string, route: string, method: string, code: string): string {
  return (
    `${root}#/paths/${step(route)}/${method}/responses/${step(code)}` +
    `/content/${step("application/json")}/schema`
  );
}

/** One stored text the document declares a display tree beside: the schema that declares the
 *  pair, and the text's own field. The two together name the tree a body has to answer, and a
 *  field name alone does not: half a dozen schemas declare a `text`, and a tree taken off one
 *  of them leaves the name standing in the others. */
interface TreePair {
  schema: string;
  field: string;
}

/** The pairs whose text the server reads a tree of on some of the records their schema shapes
 *  and not on the rest, each with what tells those records apart: the demand below is made of
 *  such a record alone, and the rest answer the text with no tree because there is none to read.
 *
 *  A priority's history states every change to the priority in acts of one shape, and the only
 *  act whose `value` is a stored text is the one stating its description: every other states a
 *  title, an owner, a rank, a state, a visibility or an issue, none of which any writer stores a
 *  tree of (`displaymodel.PriorityAct`'s own words, `api/priorities.go`'s `shapePriorityActs`,
 *  and `descriptionAct` of `api/display_trees_routes_test.go`, which holds the Go rows to the
 *  same line).
 *
 *  Each is a narrowing of one pair's demand and never of another's, and the canary below holds
 *  every one of them to a pair the walk demands, so a condition on a pair the contract no longer
 *  declares fails here rather than narrowing nothing in silence. */
const TREED_WHERE: Readonly<Record<string, Record<string, unknown>>> = {
  "PriorityAct.value": { properties: { field: { const: "description" } }, required: ["field"] },
};

/** The document again, with one demand added at every schema that declares such a pair - a
 *  property whose name is another property's with `_tree` on the end: a body that answers the
 *  text must answer its tree beside it, and that tree must hold content. A text the server
 *  stored as nothing has no tree to read and the server sends none, so the demand is made of a
 *  non-empty string alone, and a field that is absent or null demands nothing. The content is
 *  demanded because the contract's tree schema takes `{"type":"doc"}`, the empty document a row
 *  draws as nothing: a tree that holds no node answers a text that holds one with nothing, which
 *  is the row reading its own parse under another name. A pair `TREED_WHERE` holds a condition
 *  for demands its tree of the records that condition names and of no other.
 *
 *  A list of texts declares its trees as a list beside it, `_trees` on the end - an answer's
 *  chosen labels and `selected_trees` - one tree for each text at its own index. A body that
 *  answers a list holding a text must answer that list of trees, each holding content. That
 *  each text has its own tree at its own index is the Go rows' to hold
 *  (`api/chosen_label_trees_test.go`): a schema cannot compare two lists' lengths.
 *
 *  A pair whose tree its schema carries for some kinds of member alone (`TREE_PAIR_KINDS`, a
 *  reference target's name) is demanded of a member of those kinds alone, and a member of any
 *  other kind must carry no tree of it, so a kind the server starts or stops reading that tree
 *  for fails every recording that holds a member of it.
 *
 *  Every pair demanded is appended to `demanded`, named by the node that declared it, which for
 *  every pair this contract holds today is a schema of `components.schemas`. The canary below
 *  asserts that list, so what the rows validate against and what a reader is told they cover are
 *  the one derivation and cannot drift apart.
 *
 *  The demand is an `allOf` branch and never a rewritten `required`, so everything else the
 *  schema says is left as the generator wrote it and every `$ref` still resolves: ajv reads this
 *  document as it reads the first, under the pointer the first is read by. */
function demandingTrees(node: unknown, name: string, demanded: TreePair[]): unknown {
  if (node === null || typeof node !== "object") return node;
  if (Array.isArray(node)) return node.map((held) => demandingTrees(held, name, demanded));
  const copied: Record<string, unknown> = {};
  for (const [key, held] of Object.entries(node)) copied[key] = demandingTrees(held, key, demanded);
  const properties = copied.properties;
  if (properties === null || typeof properties !== "object" || Array.isArray(properties)) {
    return copied;
  }
  const holdingContent = {
    properties: { content: { type: "array", minItems: 1 } },
    required: ["content"],
  };
  const demands: unknown[] = [];
  for (const field of Object.keys(properties)) {
    const one = Object.hasOwn(properties, `${field}_tree`);
    if (!one && !Object.hasOwn(properties, `${field}_trees`)) continue;
    demanded.push({ schema: name, field });
    const trees = one ? `${field}_tree` : `${field}_trees`;
    const pair = `${name}.${field}`;
    const kinds = Object.hasOwn(TREE_PAIR_KINDS, pair) ? TREE_PAIR_KINDS[pair] : undefined;
    // The kinds are read where the member names one: a member that names no kind, or a schema
    // that stopped declaring one, is demanded the tree as any other pair's member is.
    const holdsText = {
      properties: {
        [field]: one ? { type: "string", minLength: 1 } : { type: "array", minItems: 1 },
        ...(kinds === undefined ? {} : { kind: { enum: kinds } }),
      },
      required: [field],
    };
    const where = TREED_WHERE[pair];
    demands.push({
      if: where === undefined ? holdsText : { allOf: [holdsText, where] },
      // `then` here is JSON Schema's own keyword beside `if`, and this object is handed to ajv
      // rather than awaited: the rule guards against an object a `await` would mistake for a
      // promise, which nothing here does.
      // biome-ignore lint/suspicious/noThenProperty: the JSON Schema keyword, never a thenable
      then: {
        properties: {
          [trees]: one ? holdingContent : { type: "array", minItems: 1, items: holdingContent },
        },
        required: [trees],
      },
    });
    if (kinds !== undefined) {
      demands.push({
        if: { properties: { kind: { not: { enum: kinds } } }, required: ["kind"] },
        // biome-ignore lint/suspicious/noThenProperty: the JSON Schema keyword, as above
        then: { not: { required: [trees] } },
      });
    }
  }
  if (demands.length === 0) return copied;
  const held = Array.isArray(copied.allOf) ? copied.allOf : [];
  return { ...copied, allOf: [...held, ...demands] };
}

/** Every pair the walk above demanded a tree of in the v1 document, filled as it builds the
 *  document below. */
const demandedPairs: TreePair[] = [];

/** The same of the v2 document, whose schemas declare pairs of their own. */
const demandedV2Pairs: TreePair[] = [];

// `demandingTrees` walks every node of the document and so answers `unknown`; the document it
// was given is an object, so its clone is one. The root itself stands under no name and declares
// no property, so the empty name it is walked with is recorded against nothing.
const demandedDocument = demandingTrees(document, "", demandedPairs) as Record<string, unknown>;
const demandedV2Document = demandingTrees(v2Document, "", demandedV2Pairs) as Record<
  string,
  unknown
>;
const withTrees = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
withTrees.addSchema({ $id: v1Contract.trees, ...demandedDocument });
withTrees.addSchema({ $id: v2Contract.trees, ...demandedV2Document });

const ajv = new Ajv2020({ allErrors: false, strict: false, validateFormats: false });
ajv.addSchema({ $id: v1Contract.id, ...document });
ajv.addSchema({ $id: v2Contract.id, ...v2Document });

/** The GitHub proxy's contract, which `contract_test.go` in its package holds to the proxy's own
 *  declarations, as the OpenAPI document is held to the route table. */
interface ProxyContract {
  prefix: string;
  readable: string;
  referenceGroup: string;
  checkRunsGroup: string;
  checkRunsQuery: string;
  checkRunsQueries: Record<string, boolean>;
  workflowRunsGroup: string;
  workflowRunsQuery: string;
  workflowRunsCommit: string;
  workflowRunsQueries: Record<string, boolean>;
  errorCodes: string[];
  checkRuns: Record<string, unknown>;
  workflowRuns: Record<string, unknown>;
}
const proxyContract = JSON.parse(
  readFileSync(
    fileURLToPath(
      new URL(
        "../../../envoy/internal/dispatch/githubapi/testdata/proxy-contract.json",
        import.meta.url
      )
    ),
    "utf8"
  )
) as ProxyContract;

const githubPrefix = proxyContract.prefix;
const githubReadable = new RegExp(proxyContract.readable);
const checkRunsParameter = new RegExp(proxyContract.checkRunsQuery);
const workflowRunsParameter = new RegExp(proxyContract.workflowRunsQuery);

/** `queryHolds` of proxy.go: whether `query` carries only parameters `allowed` matches, each at
 *  most once, and carries `required` unless it is empty. An empty query carries none. The
 *  contract carries the proxy's own verdicts on a set of queries, which this is held to below. */
function queryHolds(query: string, allowed: RegExp, required: string): boolean {
  if (query === "") return required === "";
  const seen = new Set<string>();
  for (const parameter of query.split("&")) {
    const match = allowed.exec(parameter);
    if (match === null) return false;
    const name = match.slice(1).find((group) => group !== undefined) ?? "";
    if (seen.has(name)) return false;
    seen.add(name);
  }
  return required === "" || seen.has(required);
}

/** The proxy's rule for a workflow-runs read's query: one commit, by its full sha, and its page. */
function workflowRunsOfOneCommit(query: string): boolean {
  return queryHolds(query, workflowRunsParameter, proxyContract.workflowRunsCommit);
}

/** The proxy's rule for a check-runs read's query: its page alone. */
function checkRunsByPage(query: string): boolean {
  return queryHolds(query, checkRunsParameter, "");
}

/** A JSON schema of exactly the fields the contract lists: "integer" or "string" for a field, a
 *  one-entry list holding an element's fields for a list, and `{"$nullable": fields}` for a field
 *  that is null when GitHub gives none. */
function exactSchema(fields: unknown): Record<string, unknown> {
  if (typeof fields === "string") return { type: fields };
  if (Array.isArray(fields)) return { items: exactSchema(fields[0]), type: "array" };
  const entries = Object.entries(fields as Record<string, unknown>);
  const [only] = entries;
  if (entries.length === 1 && only !== undefined && only[0] === "$nullable") {
    return { oneOf: [{ type: "null" }, exactSchema(only[1])] };
  }
  return {
    additionalProperties: false,
    properties: Object.fromEntries(entries.map(([name, field]) => [name, exactSchema(field)])),
    required: entries.map(([name]) => name),
    type: "object",
  };
}

/** What the dashboard reads of each answer the proxy forwards, as a schema of the members it
 *  reads: a pull request's or issue's answer passes through whole, so a member the dashboard does
 *  not read may be there or not. A check-runs or workflow-runs answer is held to exactly the
 *  members the proxy's `checkRuns` or `workflowRuns` struct keeps, the members the dashboard
 *  reads: the proxy trims both, and the workflow runs' trim also keeps a run's commit message and
 *  author from the browser. */
const githubShapes = {
  reference: {
    properties: {
      body: { type: ["string", "null"] },
      head: { properties: { sha: { type: "string" } }, type: "object" },
      merged: { type: "boolean" },
      state: { type: "string" },
      title: { type: "string" },
    },
    required: ["state", "title"],
    type: "object",
  },
  checkRuns: exactSchema(proxyContract.checkRuns),
  workflowRuns: exactSchema(proxyContract.workflowRuns),
  error: {
    oneOf: [
      {
        properties: { code: { enum: proxyContract.errorCodes }, error: { type: "string" } },
        required: ["error", "code"],
        type: "object",
      },
      { properties: { message: { type: "string" } }, required: ["message"], type: "object" },
    ],
  },
} as const;
const githubValidators = Object.fromEntries(
  Object.entries(githubShapes).map(([name, schema]) => [name, ajv.compile(schema)])
) as Record<keyof typeof githubShapes, ValidateFunction>;

function checkGithubRead(entry: Har["log"]["entries"][number], url: URL, where: string): void {
  expect(entry.request.method, `${where}: the GitHub proxy reads only`).toBe("GET");
  const path = url.pathname.slice(githubPrefix.length);
  const match = githubReadable.exec(path);
  expect(match, `${where}: the GitHub proxy forwards no such path`).not.toBeNull();
  if (match === null) return;
  const query = url.search.slice(1);
  const workflowRuns = match.groups?.[proxyContract.workflowRunsGroup] !== undefined;
  const checkRuns = match.groups?.[proxyContract.checkRunsGroup] !== undefined;
  if (workflowRuns) {
    expect(
      workflowRunsOfOneCommit(query),
      `${where}: a workflow-runs read the proxy refuses - its query names no one commit`
    ).toBe(true);
  } else if (checkRuns) {
    expect(
      checkRunsByPage(query),
      `${where}: a check-runs read the proxy refuses - its query is not its page alone`
    ).toBe(true);
  } else {
    expect(
      query,
      `${where}: a pull request or issue read the proxy refuses - it takes no query`
    ).toBe("");
  }
  const status = entry.response.status;
  let shape: keyof typeof githubShapes;
  if (status !== 200) shape = "error";
  else if (workflowRuns) shape = "workflowRuns";
  else if (checkRuns) shape = "checkRuns";
  else shape = "reference";
  expect(status === 200 || status >= 400, `${where}: the proxy answers 200 or an error`).toBe(true);
  const body = entry.response.content.text;
  expect(body, `${where}: a GitHub answer with no body`).toBeDefined();
  if (body === undefined) return;
  const validate = githubValidators[shape];
  expect(
    validate(JSON.parse(body)),
    `${where}: the ${status} answer is not what the dashboard reads of it - ${ajv.errorsText(validate.errors)}`
  ).toBe(true);
}

/** Every member of a payload that can hold a stored text: the field of every pair (`TREE_PAIRS`,
 *  which the row below holds to the pairs the document declares). An event's trees stand in a
 *  map of their own, so the demand above reaches none of them and the rule below reads an event's
 *  payload with these names instead.
 *
 *  The document declares no schema of a payload (`Event`'s `payload` is any value), so the rule
 *  matches a member to a schema of its pair as the dashboard's test matches a read: a field that
 *  values of another kind also hold (`TREE_HOLDERS`) only under a member whose type names a
 *  schema of its pair - an ask option's `label` under `options` - and every other field by its
 *  name alone. So an `issue.created`'s `title` and a `result.recorded`'s `verdict`, at the top of
 *  a payload whose own schema (an issue's, a check result's) declares no tree of either, demand
 *  none, and neither does an artifact event's `name` (`payload.name`, `payload.artifact.name`),
 *  the artifact's file name, which the app writes into a line as a string
 *  (`features/activity/activity-model.ts`) and the server reads no tree for.
 *
 *  The server reads a payload only for the fields the event's own type can hold - a body for the
 *  comment, message and suggestion families, an ask's own texts for the ask family, and nothing
 *  at all for any other type (`packages/envoy/internal/dispatch/api/event_trees.go`'s
 *  `eventPayloadTexts`). A recording is read for every field instead, because a payload that
 *  gains a text the server answers no tree for is the drift this is here to refuse. Run over the
 *  174 recordings committed today, that wider reading demands a tree in thirteen places - the
 *  body of a `comment.created`, a `message.created` and a `message.answered`, an `ask.opened`'s
 *  question, its three option labels and two of its option descriptions, and an `ask.answered`'s
 *  question and its three option labels - and every one of them is answered, so it is kept as it
 *  stands rather than narrowed to the families that file names.
 *
 *  A member holding a list of texts - an answer's `selected` - is no string, and demands nothing
 *  here: an event carries the trees of the labels a replaced answer chose, which the Activity
 *  tab's `was:` line draws, and not those of the current answer, whose options the payload's
 *  own option trees draw; the Go rows hold which (`api/chosen_label_trees_test.go`).
 *
 *  An event's `reason` is read as a word and not a text where `reasonWords` names its event type
 *  and the word: an issue claim event's while it holds one of the words `claimReasons` lists; a
 *  check state event's while it holds one of the words `checkStateReasons` lists (`no_result`,
 *  `fail` and the rest, the cause Dispatch computed for the state, for which the server answers no
 *  tree since a `check.state_changed` holds no body and no ask: `eventPayloadTexts`); and an
 *  attribution move's whatever it holds, a fixed description of the deciding input that the server
 *  answers no tree for and the event's line draws as characters (`attribution-move-reason`,
 *  `rendered: false`, in `DISPATCH_READING_SURFACES`).
 *  None of them changes how this guard reads a person's Markdown, such as an ask's resolution. */
const storedTextFields = new Set(TREE_PAIRS.map(pairField));

const claimReasons = new Set<string>(issueClaimEventPayloadFields.reason.options);

const checkStateReasons = new Set<string>(
  CheckStateChangedEventPayloadSchema.unwrap().shape.reason.options
);

/** The words each event type's `payload.reason` may hold where it is a word and carries no tree,
 *  or `"any"` where every reason that type holds is one. A type it does not name has no such
 *  word: its reason is a written text, which carries its tree. */
const reasonWords: Readonly<Record<string, ReadonlySet<string> | "any">> = {
  "issue.claimed": claimReasons,
  "issue.released": claimReasons,
  "check.state_changed": checkStateReasons,
  "issue.pull_request_attribution_changed": "any",
};

function isReasonWord(event: RecordedEvent, at: string): boolean {
  if (at !== "payload.reason") return false;
  const words = Object.hasOwn(reasonWords, event.type) ? reasonWords[event.type] : undefined;
  if (words === undefined) return false;
  if (words === "any") return true;
  const payload = event.payload;
  if (payload === null || typeof payload !== "object" || !("reason" in payload)) return false;
  return typeof payload.reason === "string" && words.has(payload.reason);
}

/** Whether this schema is an event's: one that declares a `payload` beside the `trees` map
 *  holding the display tree of every text that payload carries (model.Event's `Trees`). */
function carriesEventTrees(schema: unknown): boolean {
  if (schema === null || typeof schema !== "object" || !("properties" in schema)) return false;
  const properties = schema.properties;
  if (properties === null || typeof properties !== "object") return false;
  return Object.hasOwn(properties, "payload") && Object.hasOwn(properties, "trees");
}

/** The `$ref` of every such schema, so a response that answers a list of events is found by what
 *  the document declares and not by the routes that answer one today. */
const eventRefs = new Set(
  Object.entries(document.components?.schemas ?? {})
    .filter(([, schema]) => carriesEventTrees(schema))
    .map(([name]) => `#/components/schemas/${name}`)
);

/** Whether this response schema answers a list of events. The three routes that answer one - an
 *  issue's feed, an artifact's and the project log - each declare it as an array of `$ref`s into
 *  `components`, which is how the generator writes a slice of a named type. */
function isEventList(schema: unknown): boolean {
  if (schema === null || typeof schema !== "object" || !("items" in schema)) return false;
  const items = schema.items;
  if (items === null || typeof items !== "object" || !("$ref" in items)) return false;
  return typeof items.$ref === "string" && eventRefs.has(items.$ref);
}

/** One event of such a list, as far as the rule below reads it. */
interface RecordedEvent {
  id: number;
  type: string;
  payload: unknown;
  trees?: Record<string, unknown>;
}

/** Every stored text an event's payload holds, by the path its tree is keyed under: the field's
 *  own path rooted at the envelope, which is what the server keys the map by - `payload.body` for
 *  a comment's, `payload.options.0.label` for an ask option's. `holder` is the member `node`
 *  stands under, a list's own name for each of its items (`storedTextFields`). */
function eventTextPaths(node: unknown, at: string, holder: string, found: string[]): string[] {
  if (node === null || typeof node !== "object") return found;
  if (Array.isArray(node)) {
    for (const [index, held] of node.entries()) {
      eventTextPaths(held, `${at}.${index}`, holder, found);
    }
    return found;
  }
  for (const [key, held] of Object.entries(node)) {
    const stored =
      storedTextFields.has(key) &&
      (!Object.hasOwn(TREE_HOLDERS, key) || TREE_HOLDERS[key].includes(holder));
    if (stored && typeof held === "string" && held !== "") {
      found.push(`${at}.${key}`);
    }
    eventTextPaths(held, `${at}.${key}`, key, found);
  }
  return found;
}

/** Whether a display tree holds anything a row can draw: a `content` with a node in it. The
 *  empty document is what a text of no length reads as, and a row handed one for a text that has
 *  length draws nothing where its spec says it draws what the server read. */
function holdsContent(tree: unknown): boolean {
  if (tree === null || typeof tree !== "object" || !("content" in tree)) return false;
  return Array.isArray(tree.content) && tree.content.length > 0;
}

/** Holds every 200 answer of the recording `file` to the document that demands a tree beside
 *  every stored text, and every event such an answer lists to a tree that draws each text its
 *  payload holds. Returns how many events it read. */
function checkTrees(file: string): number {
  let events = 0;
  const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
  for (const entry of har.log.entries) {
    // A 200 alone: an error body carries no stored text of the issue the row reads, and the
    // rows of the first describe are what hold every other status to its own schema. An entry
    // this passes over - a route the contract does not cover, an answer that is no JSON - is one
    // they have already refused, so nothing is left unguarded by the quiet `continue`s here.
    if (entry.response.status !== 200) continue;
    const found = routeOf(new URL(entry.request.url).pathname);
    if (found === undefined) continue;
    const { contract, route } = found;
    const method = entry.request.method.toLowerCase();
    const declared = contract.document.paths[route]?.[method]?.responses ?? {};
    const code = declared["200"] === undefined ? "default" : "200";
    const schema = declared[code]?.content?.["application/json"]?.schema;
    const body = entry.response.content.text;
    if (
      schema === undefined ||
      body === undefined ||
      body.trim() === "" ||
      !(entry.response.content.mimeType ?? "").includes("json")
    ) {
      continue;
    }
    const validate = withTrees.getSchema(schemaPointer(contract.trees, route, method, code));
    if (validate === undefined) continue;
    const where = `${entry.request.method} ${new URL(entry.request.url).pathname} in ${file}`;
    const answered: unknown = JSON.parse(body);
    expect(
      validate(answered),
      `${where}: a stored text is answered without a display tree that draws it, so the row ` +
        `that reads it reads the browser's own parse - ${withTrees.errorsText(validate.errors)}`
    ).toBe(true);
    if (!isEventList(schema)) continue;
    // The list answered the schema above, so each of its entries holds the members an event
    // declares; what it answers beside them is whatever the recorded server sent.
    for (const event of answered as RecordedEvent[]) {
      events += 1;
      for (const at of eventTextPaths(event.payload, "payload", "payload", [])) {
        if (isReasonWord(event, at)) continue;
        expect(
          holdsContent(event.trees?.[at]),
          `${where}: event ${event.id} (${event.type}) answers ${at} without a display tree ` +
            `to draw, so the row that reads it reads the browser's own parse`
        ).toBe(true);
      }
    }
  }
  return events;
}

describe("every committed recording answers what the generated contract declares", () => {
  // An empty recordings directory is the state of this tree before the first family moved, and a
  // suite that passed over it silently would also pass over a directory a rename emptied.
  test("there is at least one recording to check", () => {
    expect(files.length).toBeGreaterThan(0);
  });

  test("the GitHub proxy rule takes what the proxy forwards and refuses the rest", () => {
    expect(githubPrefix).toBe("/api/github/rest/");
    for (const forwarded of [
      "repos/acme/web/pulls/7",
      "repos/acme/web/issues/7",
      "repos/acme/web/commits/0123abc/check-runs",
      "repos/acme/web/actions/runs",
    ]) {
      expect(githubReadable.test(forwarded), forwarded).toBe(true);
    }
    for (const refused of [
      "repos/acme/web/contents/README.md",
      "user",
      "repos/acme/web/pulls/7/files",
    ]) {
      expect(githubReadable.test(refused), refused).toBe(false);
    }
    // The ports of the proxy's query rules give each verdict the proxy's own give, as the Go test
    // wrote them into the contract.
    for (const [rule, verdicts] of [
      [workflowRunsOfOneCommit, proxyContract.workflowRunsQueries],
      [checkRunsByPage, proxyContract.checkRunsQueries],
    ] as const) {
      const entries = Object.entries(verdicts);
      expect(entries.length).toBeGreaterThan(0);
      expect(entries.filter(([query, verdict]) => rule(query) !== verdict)).toEqual([]);
    }
    for (const [path, group] of [
      ["repos/acme/web/pulls/7", proxyContract.referenceGroup],
      ["repos/acme/web/commits/0123abc/check-runs", proxyContract.checkRunsGroup],
      ["repos/acme/web/actions/runs", proxyContract.workflowRunsGroup],
    ] as const) {
      const groups = githubReadable.exec(path)?.groups ?? {};
      expect(
        Object.keys(groups).filter((name) => groups[name] !== undefined),
        path
      ).toEqual([group]);
    }
    expect(githubValidators.reference({ state: "open", title: "Ship it" })).toBe(true);
    expect(githubValidators.reference({ state: "open" })).toBe(false);
    const checkRun = {
      app: { id: 2 },
      check_suite: null,
      conclusion: null,
      id: 1,
      name: "ci",
      status: "queued",
    };
    expect(githubValidators.checkRuns({ check_runs: [checkRun] })).toBe(true);
    expect(githubValidators.checkRuns({ check_runs: [{ id: 1, name: "ci" }] })).toBe(false);
    expect(githubValidators.checkRuns({ check_runs: [{ ...checkRun, html_url: "" }] })).toBe(false);
    expect(githubValidators.checkRuns({ check_runs: [], total_count: 0 })).toBe(false);
    const run = { check_suite_id: 6, event: "push", name: "CI" };
    expect(githubValidators.workflowRuns({ total_count: 1, workflow_runs: [run] })).toBe(true);
    expect(
      githubValidators.workflowRuns({ total_count: 1, workflow_runs: [{ ...run, actor: {} }] })
    ).toBe(false);
    expect(githubValidators.error({ code: "GITHUB_PATH_REFUSED", error: "refused" })).toBe(true);
    expect(githubValidators.error({ code: "SOMETHING_ELSE", error: "refused" })).toBe(false);
  });

  test("an event's reason word carries no tree, and a written reason still does", () => {
    const claimed = { id: 1, payload: { reason: "takeover" }, type: "issue.claimed" };
    const changed = { id: 1, payload: { reason: "no_result" }, type: "check.state_changed" };
    const moved = {
      id: 1,
      payload: { reason: "the body's trailer names CORE-2" },
      type: "issue.pull_request_attribution_changed",
    };
    expect(claimReasons.size).toBeGreaterThan(1);
    expect(checkStateReasons.size).toBeGreaterThan(1);
    const rows: [string, RecordedEvent, string, boolean][] = [
      ["a claim's reason word", claimed, "payload.reason", true],
      ["a release's reason word", { ...claimed, type: "issue.released" }, "payload.reason", true],
      [
        "a claim's written reason",
        { ...claimed, payload: { reason: "the lane stalled overnight" } },
        "payload.reason",
        false,
      ],
      [
        "a claim word on a comment",
        { ...claimed, type: "comment.created" },
        "payload.reason",
        false,
      ],
      [
        "a reason on a type named for a prototype key",
        { ...claimed, type: "constructor" },
        "payload.reason",
        false,
      ],
      ["a check state's reason word", changed, "payload.reason", true],
      [
        "an empty check state reason",
        { ...changed, payload: { reason: "" } },
        "payload.reason",
        true,
      ],
      [
        "a check state's written reason",
        { ...changed, payload: { reason: "the runner lost its disk" } },
        "payload.reason",
        false,
      ],
      [
        "a check state word on a claim",
        { ...changed, type: "issue.claimed" },
        "payload.reason",
        false,
      ],
      [
        "a check state word on a comment",
        { ...changed, type: "comment.created" },
        "payload.reason",
        false,
      ],
      ["a check state's body", changed, "payload.body", false],
      ["an attribution move's reason", moved, "payload.reason", true],
      ["an attribution move's nested reason", moved, "payload.details.reason", false],
    ];
    for (const [what, event, at, word] of rows) {
      expect(isReasonWord(event, at), what).toBe(word);
    }
  });

  // A layout row reads what the page draws, and an answer whose body the recording never read
  // (`bodyUnread`) replays as an empty body the page cannot parse: the shell then draws "Could not
  // load navigation." in place of its sidebar, and the reading measures that page
  // (dispatch://INFRA-5200: a re-record left 42 such answers in the layout recordings before
  // `normalise` preferred an answer with its body). The family is read the one way the stubbed
  // layer reads it, so a changed path scheme matches no file and fails here rather than passing.
  test("no layout recording replays an answer whose body it never read", () => {
    const layout = files.filter(
      (file) => recordingFamily(file) === familyOf("layout-rule.stub.e2e.ts")
    );
    expect(layout.length, "the layout rows' recordings this guard reads").toBeGreaterThan(0);
    const unread = layout.flatMap((file) =>
      (JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har).log.entries
        .filter(bodyUnread)
        .map(({ request }) => `${file}: ${request.method} ${new URL(request.url).pathname}`)
    );
    expect(unread, "answers whose body the recording never read").toEqual([]);
  });

  for (const file of files) {
    test(file, () => {
      const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
      for (const entry of har.log.entries) {
        const url = new URL(entry.request.url);
        const where = `${entry.request.method} ${url.pathname} in ${file}`;
        expect(url.origin, `${where}: a committed recording names the placeholder origin`).toBe(
          recordedOrigin
        );
        if (url.pathname.startsWith(githubPrefix)) {
          checkGithubRead(entry, url, where);
          continue;
        }
        if (!/^\/api\/v[12]\//.test(url.pathname)) {
          expect(url.pathname, `${where}: no contract covers this route`).toBe("/auth/whoami");
          continue;
        }
        const found = routeOf(url.pathname);
        expect(found, `${where}: no route of the generated contract takes this path`).toBeDefined();
        if (found === undefined) continue;
        const { contract, route } = found;
        const method = entry.request.method.toLowerCase();
        const operation = contract.document.paths[route]?.[method];
        expect(operation, `${where}: the route declares no such method`).toBeDefined();
        const status = String(entry.response.status);
        const declared = operation?.responses ?? {};
        const code = declared[status] === undefined ? "default" : status;
        expect(
          declared[code],
          `${where}: the operation declares no ${status} and no default`
        ).toBeDefined();
        const body = entry.response.content.text;
        const mime = entry.response.content.mimeType ?? "";
        if (
          declared[code]?.content?.["application/json"]?.schema === undefined ||
          body === undefined ||
          body.trim() === "" ||
          !mime.includes("json")
        ) {
          continue;
        }
        const pointer = schemaPointer(contract.id, route, method, code);
        const validate = ajv.getSchema(pointer);
        expect(validate, `${where}: the contract holds no schema at ${pointer}`).toBeDefined();
        if (validate === undefined) continue;
        expect(
          validate(JSON.parse(body)),
          `${where}: the body fails the schema - ${ajv.errorsText(validate.errors)}`
        ).toBe(true);
      }
    });
  }
});

describe("every committed recording answers the display tree of every stored text", () => {
  // The demand above is only as wide as the pairs the document declares, and a derivation that
  // found none would make every row below pass over every recording. These are the pairs it
  // demanded, each named by the schema that declares the text and the text's own field, read
  // out of the walk itself rather than derived a second way so that what the rows validate
  // against is what the list says (`TREE_PAIRS`, which the dashboard's test reads too and holds
  // to the generated contract). A commit that adds a tree adds its pair there, and one that
  // takes a tree away has to say so there rather than leave the rows guarding nothing.
  test("the contract declares which stored texts carry a tree", () => {
    expect(demandedPairs.map(({ schema, field }) => `${schema}.${field}`).sort()).toEqual([
      ...TREE_PAIRS,
    ]);
    // The v2 document's pairs are its own schemas', which no list beside it names; a walk that
    // found none would leave every v2 answer demanded nothing.
    expect(demandedV2Pairs.length, "the pairs the v2 document declares").toBeGreaterThan(0);
  });

  // A condition that named a pair the contract no longer declares would narrow nothing, and the
  // text it excuses would go on being demanded of every record or of none with nothing said.
  test("every condition on a demand names a pair the contract declares", () => {
    const pairs = new Set(demandedPairs.map(({ schema, field }) => `${schema}.${field}`));
    expect(Object.keys(TREED_WHERE).filter((pair) => !pairs.has(pair))).toEqual([]);
  });

  // The event branch of `checkTrees` is reached through `isEventList`, and that is derived from the
  // document too: `eventRefs` is every schema declaring a `payload` beside the `trees` map, and
  // a list of events is an array whose items `$ref` one of them. A generator that renamed the
  // map, or wrapped the list in an envelope of its own, would leave the branch matching nothing
  // and every recording would pass it in silence - the drift the row above refuses for the
  // demand. So the refs it keys on are named here, as the pairs are: `Event`, and `ScopedEvent`,
  // the event an events read answers with the documents its texts resolve against for its reader.
  test("the contract declares which schema an event is", () => {
    expect([...eventRefs].sort()).toEqual([
      "#/components/schemas/Event",
      "#/components/schemas/ScopedEvent",
    ]);
  });

  for (const file of files) {
    test(file, () => {
      checkTrees(file);
    });
  }

  // A branch that read no event would hold no recording to anything, however well the refs
  // above are named. The rows above run in random order, and this row may run before any of
  // them or alone, under a `-t` filter that leaves them out. So it reads the recordings itself,
  // in their sorted order, until one yields an event, whatever ran before it.
  test("the rows above read the events the recordings answer", () => {
    let checkedEvents = 0;
    for (const file of files) {
      checkedEvents += checkTrees(file);
      if (checkedEvents > 0) break;
    }
    expect(checkedEvents).toBeGreaterThan(0);
  });
});

describe("recorded event reasons keep the display-tree boundary", () => {
  const directories = temporaryDirectories("attribution-reason-recordings");
  const literalReason = `the body's trailer "Dispatch: CORE-2"`;
  let recording: Har;
  let response: HarEntry;
  let attribution: RecordedEvent;
  let payload: Record<string, unknown>;
  let drawing: unknown;

  function* issueEventResponses() {
    for (const file of files) {
      const har = JSON.parse(readFileSync(join(recordings, file), "utf8")) as Har;
      for (const entry of har.log.entries) {
        if (
          entry.request.method !== "GET" ||
          !/^\/api\/v1\/issues\/[^/]+\/events$/.test(new URL(entry.request.url).pathname) ||
          entry.response.status !== 200 ||
          entry.response.content.text === undefined
        ) {
          continue;
        }
        const events = JSON.parse(entry.response.content.text) as DispatchEvent[];
        yield { har, entry, events };
      }
    }
  }

  beforeAll(() => {
    for (const { har, entry, events } of issueEventResponses()) {
      const found = events.find((event) => event.type === "issue.pull_request_attribution_changed");
      const tree = events.flatMap((event) => Object.values(event.trees ?? {})).find(holdsContent);
      if (found === undefined || tree === undefined) continue;
      recording = har;
      response = entry;
      attribution = { ...found, trees: undefined };
      payload = { ...found.payload, reason: literalReason };
      drawing = tree;
      return;
    }
    throw new Error(
      "No recorded issue events response carries an attribution move and a display tree"
    );
  });

  function checkEvents(events: unknown[]): number {
    const file = join(directories(), "events.har");
    const har: Har = {
      ...recording,
      log: {
        ...recording.log,
        entries: [
          {
            ...response,
            response: {
              ...response.response,
              content: { ...response.response.content, text: JSON.stringify(events) },
            },
          },
        ],
      },
    };
    writeFileSync(file, JSON.stringify(har));
    return checkTrees(relative(recordings, file));
  }

  function expectTreeRequired(event: RecordedEvent, at: string): void {
    for (const trees of [undefined, { [at]: { type: "doc", content: [] } }]) {
      expect(() => checkEvents([{ ...event, trees }])).toThrow(
        `(${event.type}) answers ${at} without a display tree`
      );
    }
    expect(checkEvents([{ ...event, trees: { [at]: drawing } }])).toBe(1);
  }

  test("recorded check-state reason codes do not hide unknown codes or ask resolution text", () => {
    for (const { events } of issueEventResponses()) {
      const state = events.find(
        (event) => event.type === "check.state_changed" && event.payload.reason !== ""
      );
      const ask = events.find(
        (event) => event.type === "ask.opened" && holdsContent(event.trees?.["payload.question"])
      );
      if (state?.type !== "check.state_changed" || ask?.type !== "ask.opened") continue;

      const code = { ...state, trees: undefined };
      expect(checkEvents([code])).toBe(1);
      expect(() =>
        checkEvents([{ ...code, payload: { ...state.payload, reason: "a new reason in prose" } }])
      ).toThrow("(check.state_changed) answers payload.reason without a display tree");
      expect(() =>
        checkEvents([
          { ...code, payload: { ...state.payload, details: { reason: ask.payload.question } } },
        ])
      ).toThrow("(check.state_changed) answers payload.details.reason without a display tree");

      // Use actual recorded prose and its display tree in the resolution field that takes prose.
      const resolution = AskResolutionSchema.parse({
        kind: "resolved",
        reason: ask.payload.question,
        actor: ask.actor,
        at: ask.created_at,
      });
      const resolved = {
        ...ask,
        type: "ask.resolved",
        payload: { ...ask.payload, state: "resolved", resolution },
      };
      expect(() => checkEvents([code, resolved])).toThrow(
        "(ask.resolved) answers payload.resolution.reason without a display tree"
      );
      const trees = { ...ask.trees, "payload.resolution.reason": ask.trees?.["payload.question"] };
      expect(checkEvents([code, { ...resolved, trees }])).toBe(2);
      return;
    }
    throw new Error("No recorded issue events response carries a check state and an ask tree");
  });

  test("literal attribution reasons need no display tree", () => {
    for (const reason of [
      undefined,
      "",
      literalReason,
      "**bold** _emphasis_ `code` [link](https://example.com/path?q=a&b=c)",
      "CORE-2 dispatch://CORE-2/artifact/spec#b-choice @reviewer acme/widgets#42",
      String.raw`the body's trailer "Dispatch: CORE-2 \"quoted\" \\branch\tname"`,
    ]) {
      expect(
        checkEvents([{ ...attribution, payload: { ...payload, reason } }]),
        `literal reason ${JSON.stringify(reason)}`
      ).toBe(1);
    }
  });

  test("other event types still require a nonempty reason tree", () => {
    for (const type of [
      "comment.created",
      "result.retracted",
      "issue.claimed",
      "issue.released",
      "future.event",
      "issue.pull_request_attribution_change",
      "issue.pull_request_attribution_changed.extra",
      "issue.pull_request_attribution_changed ",
    ]) {
      expectTreeRequired({ ...attribution, type, payload }, "payload.reason");
    }
  });

  test("nested reasons in an attribution event still require a nonempty tree", () => {
    for (const [at, nested] of [
      ["payload.details.reason", { details: { reason: literalReason } }],
      ["payload.history.0.reason", { history: [{ reason: literalReason }] }],
    ] as const) {
      expectTreeRequired({ ...attribution, payload: { ...payload, ...nested } }, at);
    }
  });

  test("other Markdown fields in the same attribution event still require a nonempty tree", () => {
    for (const [at, added] of [
      ["payload.body", { body: "Stored body" }],
      ["payload.question", { question: "Stored question" }],
      ["payload.options.0.label", { options: [{ label: "Stored option" }] }],
    ] as const) {
      expectTreeRequired({ ...attribution, payload: { ...payload, ...added } }, at);
    }
  });

  test("an attribution event does not hide another event's missing or empty tree", () => {
    const literal = { ...attribution, payload };
    const comment = {
      ...attribution,
      id: attribution.id + 1,
      type: "comment.created",
      payload: { body: "Stored comment" },
    };
    for (const trees of [undefined, { "payload.body": { type: "doc", content: [] } }]) {
      const withoutTree = { ...comment, trees };
      for (const events of [
        [literal, withoutTree],
        [withoutTree, literal],
      ]) {
        expect(() => checkEvents(events)).toThrow(
          "(comment.created) answers payload.body without a display tree"
        );
      }
    }
    expect(checkEvents([literal, { ...comment, trees: { "payload.body": drawing } }])).toBe(2);
  });

  test("an attribution event still answers the response schema", () => {
    expect(() => checkEvents([{ ...attribution, payload, id: "not-an-event-id" }])).toThrow(
      "a stored text is answered without a display tree"
    );
    expect(checkEvents([{ ...attribution, payload }])).toBe(1);
  });
});
