#!/usr/bin/env bun
import type { DispatchScope } from "../../../packages/contracts/src/dispatch-api-core.ts";
import { inline, writePage } from "./lib/markdown.ts";
import { readTable } from "./lib/reference.ts";

const V2_FIRST_RELEASE = "the first `legion-envoy` release that carries pull request #4274";

const CALLERS: Record<string, { label: string; meaning: string }> = {
  public: { label: "Anyone", meaning: "no credential is needed." },
  any: {
    label: "Human or agent",
    meaning: "a signed-in human (browser session) or an agent (bearer token).",
  },
  bearer: {
    label: "Agent only",
    meaning: "an agent's bearer token; a browser session is refused.",
  },
  browser: {
    label: "Browser sign-in only",
    meaning: "a signed-in human's browser session; a bearer token is refused.",
  },
  "sign-in": {
    label: "Current sign-in only",
    meaning:
      "a human's current sign-in. Agent credentials, including personal and broker-issued tokens, are refused.",
  },
};

const SCOPES = {
  person:
    "this credential acts as its person. A browser sign-in holds it, so does a personal token unless its owner took it away, and so does a token the secrets broker issued that acts for its person, a Dispatch sign-in's only where its person approved it.",
  "issue-create":
    "a Dispatch sign-in holds it only when requested and approved. Personal-token mint and scope-edit inputs can grant it only when explicitly named and held by the caller, never by default. The secrets broker grants it for one project to the pod `BROKER_EXCHANGE_ISSUE_CREATE_PODS` names for its account, such as a project's controller pod, when that pod trades using the key bound to its live registration and does not ask for `read`. With `DISPATCH_ISSUE_CREATE_SCOPE=on`, issue creation through either API version or an external import needs `person` or `issue-create`. A credential holding neither is refused `403 ISSUE_CREATE_SCOPE_REQUIRED`, and so is one holding `issue-create` without `person` that names a project other than the issue's. Enforcement is off by default and controls this creation refusal, not whether a grant exists. All other access, P0 and parent rules still apply. The scope grants no project access, `person` scope, unrelated write, P0, approval or credential-mint authority.",
  approve:
    "beside `person`, lets the caller review documents, answer approval asks, settle decision blocks and keep blocks. It also lets the caller revoke credential grants, machine logins, sign-ins and personal tokens. Creating or changing a personal token and deciding a credential request also need `approve`. A browser sign-in holds it, as does a personal token whose owner granted it. A confirmed box sign-in's token holds it but cannot create or approve credentials. The broker keeps its approve-only token and uses it through its proxy on the approve list's routes. No Dispatch credential holds `approve` without `person`.",
  p0: "opens no route. It lets a write make work P0. A priority of 0 on `POST /api/v2/issues` and `PATCH /api/v2/issues/{key}`, and on the same routes under `/api/v1`, needs it when the write makes the issue's own priority 0. An issue with no priority of its own takes the priority of the nearest issue above it that has one (`resolved_priority`). So a move under another parent (`parent` on `PATCH /api/v2/issues/{key}` and on `PATCH /api/v1/issues/{key}`) and a clear of the issue's own priority (`priority: null`) need `p0` where the issue, or an issue under it that takes its priority from it, goes from P1 to P3, or none, to P0. A new issue with no priority of its own under a parent that reads P0 needs `p0` too, unless the writer's session is the architect of that parent. The project's registered Legion controller can make all four writes in its own project without `p0`. Its broker credential must prove the registered session, and Dispatch binds a controller for P0 only when its project's daemon, running under `dispatch_token_broker` with `controller_p0` on, publishes it. A move that sets no parent needs no scope, and neither does `unlink_children` on `PATCH /api/v2/issues/{key}` or on `POST /api/v1/issues/{key}/status-change`: a detach makes no issue P0. Keeping P0, lowering it, priorities 1 to 3 and a move that leaves every priority as it was need no scope. A browser sign-in holds `p0`. A personal token holds it only where its maker gave it, and may hold it alone: no mint gives it by default. Of the tokens the secrets broker issues, only a Dispatch sign-in's holds `p0`, and only where its person ticked it on the machine-login page, which starts it unticked. No shared token or service-account token holds `p0`.",
  settings:
    "allows writes to Dispatch settings, every `dispatch config set` and `unset` among them. A browser holds it; a personal token holds it only when its maker selects it. A read-only token cannot hold it. No token the secrets broker issues holds it, and a Dispatch sign-in cannot ask for it. Where its project's daemon runs under `dispatch_token_broker` with `controller_p0` on (Dispatch binds a controller for P0 and settings only from that daemon's publication), a project's registered Legion controller writes its own project's four project settings (`default-assignee`, `proven-sessions`, and its architecture and spec sources) without it, on a broker credential that proves the controller's session: the routes and members that admit it say so. It writes no setting of the whole deployment without it.",
} satisfies Record<DispatchScope, string>;

const KINDS: Record<string, { label: string; meaning: string }> = {
  collection: {
    label: "a list",
    meaning:
      "a list of items. It answers `{items, total, limit, offset}` and takes `limit` and `offset`, and a `POST` to it creates an item.",
  },
  log: {
    label: "a log",
    meaning:
      "a list read in order by one position field, which its `after` and `before` take, answered as a list is.",
  },
  item: { label: "an item", meaning: "one item, at its list's path and its key." },
  singleton: {
    label: "a singleton",
    meaning: "one object with no key of its own.",
  },
  state: {
    label: "a state",
    meaning: "an item's state, which a `PUT` moves with a body whose `state` names the new one.",
  },
  report: {
    label: "a report",
    meaning:
      "a read computed from what Dispatch stores that is no list, so it answers no envelope.",
  },
  computation: { label: "a computation", meaning: "a computation that stores nothing." },
  bytes: {
    label: "bytes",
    meaning: "a read that answers bytes.",
  },
  stream: { label: "a stream", meaning: "a read that answers server-sent events." },
};

const POSITIONS: Record<string, string> = {
  integer: "an integer",
  "time,id": "a time and an id, `<RFC 3339 time>,<id>`",
};

interface Route {
  method: string;
  path: string;
  auth: string;
  scopes?: string[];
  description: string;
}

interface RouteV2 extends Route {
  scopes: string[];
  resource: string;
  kind: string;
  key: string;
  time_fields: string[];
  position: { field: string; type: string } | null;
  list: { default_limit: number | null; max_limit: number | null } | null;
  cross_project: boolean;
}

const DECLARATIONS = [
  "no_request_key",
  "caller_introspection",
  "answers_as_of",
  "releases_refusals",
] as const;

type Declaration = (typeof DECLARATIONS)[number];

interface RouteDeclaration extends Record<Declaration, boolean> {
  method: string;
  path: string;
}

function checkCaller(route: Record<string, unknown>, scopes: unknown): void {
  if (!Object.hasOwn(CALLERS, route.auth as string)) {
    throw new Error(`route ${route.method} ${route.path} has unknown auth ${route.auth}`);
  }
  if (!Array.isArray(scopes)) {
    throw new Error(`route ${route.method} ${route.path} has unreadable scopes`);
  }
  for (const scope of scopes) {
    if (typeof scope !== "string" || !Object.hasOwn(SCOPES, scope)) {
      throw new Error(`route ${route.method} ${route.path} needs unknown scope ${scope}`);
    }
  }
}

function readRoutesV1(): Route[] {
  return readTable("envoy-dispatch", ["routes"], "routes", [
    "method",
    "path",
    "auth",
    "description",
  ]).map((route) => {
    if (route.scopes !== undefined && (!Array.isArray(route.scopes) || route.scopes.length === 0)) {
      throw new Error(`route ${route.method} ${route.path} has unreadable scopes`);
    }
    checkCaller(route, route.scopes ?? []);
    return route as unknown as Route;
  });
}

function readRoutesV2(): RouteV2[] {
  return readTable("envoy-dispatch", ["routes", "--version", "2"], "items", [
    "method",
    "path",
    "auth",
    "description",
  ]).map((route) => {
    const where = `route ${route.method} ${route.path}`;
    checkCaller(route, route.scopes);
    for (const field of ["resource", "kind", "key"]) {
      if (typeof route[field] !== "string") {
        throw new Error(`${where} has a ${field} that is not text`);
      }
    }
    if (route.kind !== "" && !Object.hasOwn(KINDS, route.kind as string)) {
      throw new Error(`${where} has unknown kind ${route.kind}`);
    }
    const timeFields = route.time_fields;
    if (!Array.isArray(timeFields) || timeFields.some((field) => typeof field !== "string")) {
      throw new Error(`${where} has unreadable time_fields`);
    }
    const position = route.position as Record<string, unknown> | null;
    if (
      position !== null &&
      (typeof position?.field !== "string" || !Object.hasOwn(POSITIONS, position.type as string))
    ) {
      throw new Error(`${where} has unreadable position ${JSON.stringify(position)}`);
    }
    const list = route.list as Record<string, unknown> | null;
    if (list !== null) {
      const bounds = [list?.default_limit, list?.max_limit];
      const whole = bounds.every((bound) => bound === null);
      if (!whole && !bounds.every((bound) => typeof bound === "number")) {
        throw new Error(`${where} has unreadable list ${JSON.stringify(list)}`);
      }
    }
    if (typeof route.cross_project !== "boolean") {
      throw new Error(`${where} has a cross_project that is not true or false`);
    }
    return route as unknown as RouteV2;
  });
}

function readRouteDeclarations(): RouteDeclaration[] {
  return readTable("envoy-dispatch", ["route-declarations"], "routes", ["method", "path"]).map(
    (route) => {
      for (const field of DECLARATIONS) {
        if (typeof route[field] !== "boolean") {
          throw new Error(
            `route ${route.method} ${route.path} has a ${field} that is not true or false`
          );
        }
      }
      return route as unknown as RouteDeclaration;
    }
  );
}

function codeList(names: readonly string[]): string {
  const spans = names.map((name) => `\`${name}\``);
  return spans.length === 1 ? spans[0] : `${spans.slice(0, -1).join(", ")} and ${spans.at(-1)}`;
}

function declaring(routes: readonly RouteDeclaration[], declaration: Declaration): string {
  const names = routes
    .filter((route) => route[declaration])
    .map((route) => `${route.method} ${route.path}`);
  if (names.length === 0) {
    throw new Error(`envoy-dispatch route-declarations marks no route ${declaration}`);
  }
  return codeList(names);
}

const PAST_TIME_V1 =
  "A GET route that answers `as_of` takes an RFC 3339 time and answers what existed at that time, the cut. Its answer names the cut in the `Dispatch-As-Of` header, and names each member that it leaves out in `Dispatch-As-Of-Absent` where it leaves out any. Every other route below refuses `as_of` `400 AS_OF_NOT_SERVED`. The description of each GET route below says which of the two it does, and how it answers a read-only token that carries a cut.";

function pastTimeV2(unbound: string, introspection: string, answering: string): string {
  const unboundRefusal =
    unbound === ""
      ? ""
      : `, and the routes at ${unbound} refuse it \`400 AS_OF_NOT_SERVED\`, as they do under \`/api/v1\``;
  return `Of the routes below, ${answering} answer \`as_of\`, and the description of each says what it answers then. Any other route whose query the server reads refuses \`as_of\` \`400 QUERY_KEY_UNKNOWN\`, as it refuses every key it does not declare${unboundRefusal}. For a read-only token that carries a cut, the routes that answer \`as_of\` answer as of the cut and read no \`as_of\` of the request, \`GET /api/v2/me\` names the cut, \`GET /api/v2/reference-reads\` passes the token to each read that it names, which answers it as its own route does, and the caller-introspection routes (${introspection}) answer with no cut. Every other read refuses the token with \`403 AS_OF_TOKEN_NOT_SERVED\`.`;
}

function callerSections(pastTime: string, introspection: string): string[] {
  return [
    "## Who may call a route",
    "",
    ...Object.values(CALLERS).map(({ label, meaning }) => `- **${label}**: ${meaning}`),
    "",
    "## The scopes a route or field value needs",
    "",
    'A route, or one value of a field on a route, can need OAuth scopes of the credential that calls it. The credential must hold every scope the route or value needs. A credential that lacks a needed scope is refused `403 OAUTH_SCOPE_REQUIRED` naming the scope, under `WWW-Authenticate: Bearer error="insufficient_scope", scope="<scope>"` (RFC 6750 section 3.1). The shared agent token a deployment configures, a Kubernetes service-account token and a broker-issued token scoped to a project hold no OAuth scope.',
    "",
    ...Object.entries(SCOPES).map(([scope, meaning]) => `- \`${scope}\`: ${meaning}`),
    "",
    `A read-only token is any token that holds \`read\`: one the secrets broker minted from a read entry or narrowed because its trade asked for \`read\`, or a personal token minted with \`read\`. It holds \`person\` at most, never \`approve\` or \`p0\`. Dispatch serves it on the GET routes it classes as reads (each route's \`Read\` in the source) and on caller-introspection routes (${introspection}). It refuses it \`403 READ_ONLY_TOKEN\` on every other \`/api/v1\` and \`/api/v2\` route, on a read that takes no read-only token (its \`Read\` sets \`RefuseReadOnly\`), on \`GET /ws/live\` and, for a token the broker minted, on \`GET /ws/doc/{room}\`, with no challenge header, before it reads the route's scopes. A read can still refuse it: \`403 OAUTH_SCOPE_REQUIRED\` where the read needs a scope that the token lacks, or a refusal of the route's own. Dispatch holds the tokens of the services \`dispatch-judge\` and \`legion-full-suite-publisher\` to the few routes that each needs, and answers another route \`401\` for \`dispatch-judge\`. A read-only token that carries a cut reads as of its cut on each route that answers \`as_of\`. \`GET /api/v1/whoami\` and \`GET /api/v2/me\` name the cut, caller-introspection routes answer with no cut, and a read of several records passes the token to each read that it names. Every other read, \`GET /ws/live\` and \`GET /ws/doc/{room}\` refuse it \`403 AS_OF_TOKEN_NOT_SERVED\`. The route index does not carry the read class, so this page does not mark those routes.`,
    "",
    "Path parameters are the `{name}` segments of a path.",
    "",
    "## Reads at a past time",
    "",
    pastTime,
    "",
  ];
}

function routeLines(route: Route): string[] {
  const lines = [`### ${route.method} ${route.path}`, "", inline(route.description), ""];
  lines.push(`- **Who may call:** ${CALLERS[route.auth]?.label}`);
  if (route.scopes !== undefined && route.scopes.length > 0) {
    lines.push(`- **Needs the scope:** ${codeList(route.scopes)}`);
  }
  const parameters = [...route.path.matchAll(/\{([^{}]+)\}/g)].map((match) => `\`${match[1]}\``);
  if (parameters.length > 0) {
    lines.push(`- **Path parameters:** ${parameters.join(", ")}`);
  }
  return lines;
}

function routeLinesV2(route: RouteV2): string[] {
  const lines: string[] = [];
  if (route.resource !== "" && route.kind !== "") {
    const keyed = route.key === "" ? "" : `, keyed by \`${route.key}\``;
    lines.push(`- **Serves:** \`${route.resource}\`, ${KINDS[route.kind]?.label}${keyed}`);
  }
  if (route.time_fields.length === 1) {
    lines.push(`- **Time window:** \`from\` and \`to\` on \`${route.time_fields[0]}\``);
  } else if (route.time_fields.length > 1) {
    const fields = route.time_fields.map((field) => {
      const window = field.replace(/_at$/, "");
      return `\`${window}_from\` and \`${window}_to\` on \`${field}\``;
    });
    lines.push(`- **Time windows:** ${fields.join("; ")}`);
  }
  if (route.position !== null) {
    lines.push(
      `- **Read in order by:** \`${route.position.field}\`, ${POSITIONS[route.position.type]}, in \`after\` and \`before\``
    );
  }
  if (route.list !== null) {
    lines.push(
      route.list.max_limit === null
        ? "- **Page:** every item, unless the request names a `limit`"
        : `- **Page:** ${route.list.default_limit} items when the request names no \`limit\`, at most ${route.list.max_limit}`
    );
  }
  if (route.cross_project) {
    lines.push(
      "- **Across projects:** every project unless a repeatable `project` filter names some"
    );
  }
  return lines;
}

function groupedRoutes<R extends Route>(routes: R[], extra: (route: R) => string[]): string[] {
  const groups = Map.groupBy(routes, (route) => route.path.split("/")[3] ?? "");
  const lines: string[] = [];
  for (const resource of [...groups.keys()].sort()) {
    const words = resource.replaceAll("-", " ");
    const title = resource === "" ? "Index" : words.charAt(0).toUpperCase() + words.slice(1);
    lines.push(`## ${title}`, "");
    for (const route of groups.get(resource) ?? []) {
      lines.push(...routeLines(route), ...extra(route), "");
    }
  }
  return lines;
}

function unboundPaths(routes: RouteV2[]): string {
  const paths = new Set(routes.filter((route) => route.kind === "").map((route) => route.path));
  return paths.size === 0 ? "" : codeList([...paths]);
}

function renderV2(routes: RouteV2[], declarations: readonly RouteDeclaration[]): string {
  const unbound = unboundPaths(routes);
  const introspection = declaring(declarations, "caller_introspection");
  return [
    `Dispatch serves ${routes.length} routes under \`/api/v2\`, from ${V2_FIRST_RELEASE}. A running server lists the same table at \`GET /api/v2\`, which needs no credential. \`/api/v1\` is deprecated and its routes go one by one: [HTTP API v1](/legion/dispatch/reference/api-v1/) lists the routes that are left and says what a removed one answers.`,
    "",
    "## What a route keeps",
    "",
    "- A list answers `{items, total, limit, offset}`. A `limit` outside the route's bounds is refused `400 INVALID_LIMIT`, and an `offset` that is not a whole number of 0 or more `400 INVALID_OFFSET`. A list whose description names an `include` that renders each listed row takes at most 20 items, whatever its own bounds, when the request names that `include`. The global event log (`GET /api/v2/events`) and the caller's dismissed threads (`GET /api/v2/me/threads?state=dismissed`) answer `total: null`, since counting either costs more than its page.",
    "- A log reads `after` and `before` in its one position field. An `after` past the log's last position, and a value not written as that field is, are refused `400 POSITION_INVALID`, naming the parameter and the field. `GET /api/v2/me/threads` reads them only with `state=dismissed`, and refuses them `400 INVALID_QUERY` in every other state.",
    `- A refusal is a problem (RFC 9457), served as \`application/problem+json\`: \`type\`, \`title\`, \`status\` and \`detail\`, then its \`code\`, its \`error\` and the members some codes add beside them, such as the \`candidates\` of \`409 TARGET_AMBIGUOUS\`. \`detail\` equals \`error\`, and \`type\` names the code's entry in [Problem types](/legion/dispatch/reference/problems/). Some refusals keep \`{code, error}\` and those members under \`application/json\`: each refusal that the route of a test hook under \`/api/v2/_test/\` writes, its layers' included, and each refusal outside \`/api/v2\` and \`/api/internal\`, except that \`GET /assets/{chunk}.js.map\`, a source map of the web page, answers its own as problems. Each code is one of one list the server declares, and one condition takes one code on every route.`,
    "- A query key the route does not declare is refused `400 QUERY_KEY_UNKNOWN`, whose body also names the `key` and every key the route `declared`. A body member the route does not declare is ignored, unless the route's description says that it always refuses one. A write sent with `Prefer: handling=strict` is refused instead, `400 INVALID_INPUT`, whose `undeclared` names each such member by its path, such as `ops[2].titel`. An answer to a write whose body was checked so says `Preference-Applied: handling=strict`.",
    `- Every \`POST\`, \`PATCH\`, \`PUT\` and \`DELETE\` takes an \`Idempotency-Key\` header, except the routes declared without request keys: ${declaring(declarations, "no_request_key")}; a key sent to one of them keeps no keyed answer. Once a request runs under its key, the key keeps a \`2xx\` answer, a \`503 CHECK_STATES_UNSETTLED\`, and each \`4xx\` but \`401\`, \`403 ISSUE_CREATE_SCOPE_REQUIRED\`, \`408\`, \`429\`, the \`403 THREAD_FORBIDDEN\` of a comment that has neither an issue nor a document, and a \`409\` with the code \`STALE_EPOCH\`, \`PARENT_CONTENDED\` or \`KEY_IN_FLIGHT\`. The key of ${declaring(declarations, "releases_refusals")} keeps no \`4xx\` at all, since such a refusal can name a node of the graph that another sender of the key may not read: a repeat after a refusal runs again, so it may succeed, and a request with a different body under the same key runs too. A repeat of a request whose answer the key keeps is marked \`Idempotency-Replayed: ?1\`. A refusal made before the request runs, such as \`409 EPOCH_NOT_RAISED\`, takes no key, and no other \`5xx\` is kept. The mint of a personal agent token keeps no answer however it is answered, since its answer holds the token: a repeat of a mint that made one answers \`409 KEY_COMMITTED\`, and of one that made none runs again.`,
    "- A `PUT` whose whole body equals the object's present state and fields, sent by whoever set them, answers `200` with the object and writes nothing.",
    "- A path that names an object Dispatch stores, which does not exist, answers `404` with that object's code, such as `ISSUE_NOT_FOUND`. A `{session_id}` and a repository's app installation keep the answer `/api/v1` gives: Dispatch cannot tell a session that never existed from one that has gone, and GitHub answers alike for a missing repository and one the App cannot see.",
    "- A path no route serves answers `404 NO_ROUTE`. A route that `/api/v2` had and has no longer answers `410 API_ROUTE_ENDED`, whose `error` names the route that took its place, or says that none did.",
    "",
    ...(unbound === ""
      ? []
      : [
          `The routes at ${unbound} answer a refusal as a problem too. They keep the shape and the other answers they have at the same path under \`/api/v1\`, and they name nothing of what they serve below.`,
          "",
        ]),
    ...callerSections(
      pastTimeV2(unbound, introspection, declaring(declarations, "answers_as_of")),
      introspection
    ),
    "## What a route serves",
    "",
    "A route below names the resource it serves and what kind of thing that is:",
    "",
    ...Object.values(KINDS).map(({ label, meaning }) => `- **${label}**: ${meaning}`),
    "",
    ...groupedRoutes(routes, routeLinesV2),
  ].join("\n");
}

function renderV1(routes: Route[], declarations: readonly RouteDeclaration[]): string {
  return [
    `\`/api/v1\` is deprecated. [HTTP API](/legion/dispatch/reference/api/) lists the \`/api/v2\` routes that replace it, which Dispatch serves from ${V2_FIRST_RELEASE}. From that release on, an \`/api/v1\` answer carries a \`Deprecation\` header (RFC 9745) and a \`Link\` header with \`rel="successor-version"\` that names the \`/api/v2\` route answering for it, or \`GET /api/v2\` for a post-freeze \`/api/v1\` route awaiting its \`/api/v2\` route.`,
    "",
    "Its routes go one by one. A request under `/api/v1` that no route serves answers `410 API_V1_ENDED`: its `error` names the request and, where the server knows it, the call to make in its place, points to `GET /api/v2` and says how to update the `dispatch` command. For a request of the web app these words are in `hint`, and `error` tells the person to reload the page.",
    "",
    `Dispatch serves ${routes.length} routes under \`/api/v1\`. A running server lists the same table at \`GET /api/v1\`, which needs no credential.`,
    "",
    ...callerSections(PAST_TIME_V1, declaring(declarations, "caller_introspection")),
    ...groupedRoutes(routes, () => []),
  ].join("\n");
}

writePage({
  path: "dispatch/reference/api.md",
  title: "HTTP API",
  description:
    "Every route Dispatch serves under /api/v2: method, path, who may call it, the OAuth scopes it needs, what it serves and how a client pages it, and what it does.",
  sources: ["packages/envoy/internal/dispatch/api"],
  body: () => renderV2(readRoutesV2(), readRouteDeclarations()),
});

writePage({
  path: "dispatch/reference/api-v1.md",
  title: "HTTP API v1 (deprecated)",
  description:
    "Every route Dispatch still serves under the deprecated /api/v1: method, path, who may call it, the OAuth scopes it needs, and what it does.",
  sources: ["packages/envoy/internal/dispatch/api"],
  body: () => renderV1(readRoutesV1(), readRouteDeclarations()),
});
