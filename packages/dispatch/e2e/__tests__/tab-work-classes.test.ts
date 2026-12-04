import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

import { DISPATCH_EVENT_TYPES, EVENT_PAYLOAD_CONTRACTS, type EventType } from "@legion/contracts";

import * as api from "../api";
import {
  type ClassContext,
  type ClassSource,
  hookOwner,
  inboxAskOpened,
  TAB_WORK_CLASSES,
  type TabWorkApi,
} from "../tab-work/classes";

// The inventory of R1's event classes: one for each type of `DISPATCH_EVENT_TYPES`, each from
// its product write or from the test hook. The context every write and payload is built from is
// the real server's: the subjects file and A's comments that `e2e/tools/capture-live.ts` captured
// at the `ci` shape.

const fixtures = new URL("./fixtures/tab-work/", import.meta.url);
const read = (name: string): unknown => JSON.parse(readFileSync(new URL(name, fixtures), "utf8"));
const field = (value: unknown, key: string): unknown =>
  typeof value === "object" && value !== null ? Reflect.get(value, key) : undefined;
const text = (value: unknown, key: string): string => {
  const found = field(value, key);
  if (typeof found !== "string") throw new Error(`the fixture holds no ${key}`);
  return found;
};

const subjects = read("subjects.json");
const comments = field(field(read("answers/comments-twice.equal.json"), "first"), "body");
const roster = field(subjects, "roster_sessions");
const blocks = field(subjects, "block_ids");

const context: ClassContext = {
  otherLogin: text(subjects, "other_person"),
  projectKey: text(subjects, "project"),
  pullRequestUrl: text(subjects, "pull_request_url"),
  readerLogin: text(subjects, "reader"),
  rosterSession: Array.isArray(roster) && typeof roster[0] === "string" ? roster[0] : "",
  round: 1,
  secondIssue: text(subjects, "second_issue"),
  specArtifactId: text(subjects, "spec_artifact_id"),
  specBlockId: Array.isArray(blocks) && typeof blocks[0] === "string" ? blocks[0] : "",
  specSlug: text(subjects, "spec_slug"),
  subjectAskId: text(subjects, "subject_ask_id"),
  subjectCommentId: text(Array.isArray(comments) ? comments[0] : undefined, "id"),
  subjectIssue: text(subjects, "subject_issue"),
};

const entries = Object.entries(TAB_WORK_CLASSES) as [EventType, ClassSource<EventType>][];

/** The types of `types` that `classes` holds no entry of, and the keys it holds that are no type. */
function inventoryGaps(classes: object, types: readonly string[]) {
  const keys = Object.keys(classes);
  return {
    extra: keys.filter((key) => !types.includes(key)).sort(),
    missing: types.filter((type) => !keys.includes(type)).sort(),
  };
}

test("the classes are exactly the types of DISPATCH_EVENT_TYPES", () => {
  expect(DISPATCH_EVENT_TYPES.length).toBeGreaterThan(0);
  expect(inventoryGaps(TAB_WORK_CLASSES, DISPATCH_EVENT_TYPES)).toEqual({ extra: [], missing: [] });
  expect(Object.keys(TAB_WORK_CLASSES)).toHaveLength(DISPATCH_EVENT_TYPES.length);
  for (const [type, entry] of entries) expect(entry.event).toBe(type);
});

// The comparison above is what fails when a type joins the list with no class: planted here, a
// type the map does not hold is named, and a key the list does not hold is named too.
test("a type with no class, and a class of no type, are each named", () => {
  const planted = [...DISPATCH_EVENT_TYPES, "made.up"];
  expect(inventoryGaps(TAB_WORK_CLASSES, planted).missing).toEqual(["made.up"]);
  expect(
    inventoryGaps({ ...TAB_WORK_CLASSES, "also.made.up": 1 }, DISPATCH_EVENT_TYPES).extra
  ).toEqual(["also.made.up"]);
});

test("each product write calls its named e2e/api.ts helper once, and says why it makes one event", async () => {
  const writes = entries.filter(([, entry]) => entry.source === "write");
  expect(writes.length).toBeGreaterThan(0);
  for (const [type, entry] of writes) {
    if (entry.source !== "write") continue;
    expect(typeof Reflect.get(api, entry.helper), `${type}'s helper ${entry.helper}`).toBe(
      "function"
    );
    expect(entry.oneEvent.length, `${type}'s reason`).toBeGreaterThan(0);
    const calls: string[] = [];
    const stand = (name: string) => async () => {
      calls.push(name);
      return {};
    };
    const recording = {
      createComment: stand("createComment"),
      createIssue: stand("createIssue"),
      editArtifact: stand("editArtifact"),
      patchIssue: stand("patchIssue"),
      publishTestEvent: stand("publishTestEvent"),
    } as unknown as TabWorkApi;
    await entry.write(recording, context);
    expect(calls, type).toEqual([entry.helper]);
  }
});

test("each hook entry names its owner, a payload its type's contract reads, and its reason", () => {
  const hooks = entries.filter(([, entry]) => entry.source === "hook");
  expect(hooks.length).toBeGreaterThan(0);
  for (const [type, entry] of hooks) {
    if (entry.source !== "hook") continue;
    expect(entry.reason.length, `${type}'s reason`).toBeGreaterThan(0);
    const payload = entry.payload(context);
    // The contract read as a plain value: its generic type, a union over every event type, is too
    // deep for the checker to follow member by member inside this loop.
    const contract: unknown = EVENT_PAYLOAD_CONTRACTS[type];
    const zod = field(contract, "zod");
    if (zod !== undefined) {
      // The contract's own zod schema, read as a parser of any value.
      const schema = zod as {
        safeParse(value: unknown): { success: boolean; error?: { message: string } };
      };
      const parsed = schema.safeParse(payload);
      expect(parsed.success, `${type}: ${parsed.error?.message ?? ""}`).toBe(true);
    } else {
      // A payload whose contract is an OpenAPI component: every property it requires is there.
      const document = JSON.parse(
        readFileSync(
          new URL("../../../contracts/schemas/dispatch-openapi.json", import.meta.url),
          "utf8"
        )
      );
      const component = field(contract, "openapi");
      if (typeof component !== "string") throw new Error(`${type} names no OpenAPI component`);
      const required: string[] = document.components.schemas[component].required;
      expect(
        required.filter((name) => field(payload, name) === undefined),
        type
      ).toEqual([]);
    }
  }
});

// The hook refuses an owner on a type the server writes with none, and no owner on any other type
// (`publishedPayloads` in event_publish_hook.go, EVENT_OWNER_INPUT), so each entry's owner is
// held to the Go table of ownerless types.
test("each hook entry's owner is one the hook takes for its type", () => {
  const go = readFileSync(
    new URL("../../../envoy/internal/dispatch/api/event_publish_hook.go", import.meta.url),
    "utf8"
  );
  const ownerless = [...go.matchAll(/^\s*"([a-z_.]+)":\s*\{ownerless: true/gmu)].map(
    (match) => match[1]
  );
  expect(ownerless.length).toBeGreaterThan(0);
  for (const [type, entry] of entries) {
    if (entry.source !== "hook") continue;
    expect(entry.owner === "none", type).toBe(ownerless.includes(type));
    const owner = hookOwner(entry.owner, context);
    expect(owner === null, type).toBe(entry.owner === "none");
  }
});

test("the Inbox's ask.opened entry is the hook's: an ask on B that waits on bob and no ask row holds", () => {
  const entry = TAB_WORK_CLASSES["ask.opened"];
  expect(entry.source).toBe("hook");
  if (entry.source !== "hook") return;
  expect(hookOwner(entry.owner, context)).toEqual({ issue: context.secondIssue });
  const payload = entry.payload(context);
  expect(payload.asked_of).toBe("bob");
  expect(payload.issue_key).toBe(context.secondIssue);
  expect(payload.state).toBe("open");
  // Every ask id the seeded data holds: the Inbox's rows, and A's asks.
  const inbox = field(field(read("answers/inbox-twice.equal.json"), "first"), "body");
  const issue = field(field(read("answers/issue-twice.equal.json"), "first"), "body");
  const openAsks = field(issue, "open_asks");
  const held = [
    ...(Array.isArray(inbox) ? inbox : []).map(
      (row) => field(field(row, "ask"), "id") ?? field(row, "id")
    ),
    ...(Array.isArray(openAsks) ? openAsks : []).map((ask) => field(ask, "id")),
  ].filter((id) => typeof id === "string");
  expect(held).toContain(context.subjectAskId);
  expect(held).not.toContain(payload.id);
  // Two windows publish two asks: a new id each time.
  expect(entry.payload(context).id).not.toBe(payload.id);
});

// The capture published the Inbox's ask.opened through the hook and read the Inbox around it: the
// event reached the socket, and neither Inbox answer holds a row of it.
test("the captured Inbox answers around the published ask hold no row of it", () => {
  const frames = read("frames.json");
  const published = (Array.isArray(frames) ? frames : [])
    .map((frame) => field(frame, "frame"))
    .filter((frame) => field(frame, "type") === "event")
    .map((frame) => field(frame, "event"))
    .find(
      (event) =>
        field(event, "type") === "ask.opened" && field(field(event, "actor"), "id") === "e2e-seed"
    );
  const id = field(field(published, "payload"), "id");
  expect(typeof id).toBe("string");
  const around = read("answers/inbox-across-the-hook-ask.equal.json");
  for (const side of ["first", "second"]) {
    expect(JSON.stringify(field(field(around, side), "body"))).not.toContain(String(id));
  }
  expect(inboxAskOpened(context, String(id)).id).toBe(String(id));
});
