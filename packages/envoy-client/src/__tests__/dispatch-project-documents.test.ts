import { beforeEach, describe, expect, test } from "bun:test";
import type { ArtifactV2 } from "@legion/contracts/dispatch-api-v2";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { artifactListAnswer } from "../../test/artifact-list";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

const TOKEN = fixtureSecret("dsp");

const document = (number: number): ArtifactV2 => ({
  id: `id-${number}`,
  issue_key: null,
  project: "DSP",
  session_id: null,
  ref_key: `DSP/slug-${number}`,
  slug: `slug-${number}`,
  name: `Name ${number}`,
  kind: "file",
  primary: false,
  created_by: { kind: "session", id: "ses-0" },
  created_at: "2026-11-24T00:00:00Z",
  latest_version: 1,
  latest_version_at: "2026-11-24T00:00:00Z",
  latest_version_size: 6,
  version_count: 1,
  unsettled: null,
});

const documents = (count: number) =>
  Array.from({ length: count }, (_, index) => document(index + 1));

let held: ArtifactV2[] = [];
let lists: string[] = [];
let answerList: (list: number) => Response | undefined;

beforeEach(() => {
  held = [];
  lists = [];
  answerList = () => undefined;
});

const stubDispatch = (async (input: string | URL | Request, init?: RequestInit) => {
  const request = new Request(input, init);
  request.signal.throwIfAborted();
  const url = new URL(request.url);
  lists.push(`${url.pathname}${url.search}`);
  return answerList(lists.length) ?? artifactListAnswer(url, held);
}) as typeof fetch;

const client = (signal?: AbortSignal) =>
  new DispatchClient("http://dispatch.test", bearerCredential(TOKEN), stubDispatch, { signal });

const idsOf = (rows: readonly { readonly id: string }[]) => rows.map((row) => row.id);

describe("listProjectDocuments", () => {
  test.each([
    [400, "INVALID_QUERY", "reference"],
    [400, "QUERY_KEY_UNKNOWN", "issue"],
    [400, "QUERY_KEY_UNKNOWN", null],
    [404, "PROJECT_NOT_FOUND", null],
    [422, "QUERY_KEY_UNKNOWN", "reference"],
    [500, "INTERNAL", null],
  ])("passes on a %i %s that names key %s", async (status, code, key) => {
    held = documents(3);
    answerList = () => Response.json({ code, error: "refused", key }, { status });
    await expect(
      client().listProjectDocuments("DSP", { reference: "slug-2" })
    ).rejects.toMatchObject({ name: "DispatchServiceError", status, code, message: "refused" });
    expect(lists).toHaveLength(1);
  });

  test("asks for the one document that a reference names once", async () => {
    held = documents(450);
    expect(idsOf(await client().listProjectDocuments("DSP", { reference: "Name 450" }))).toEqual([
      "id-450",
    ]);
    expect(lists).toEqual([
      "/api/v2/artifacts?project=DSP&issue=none&reference=Name+450&limit=200",
    ]);
  });
});

describe("listProjectDocuments of a list of several pages", () => {
  test.each([
    [0, 1],
    [200, 1],
    [201, 2],
    [450, 3],
  ])("reads a list of %i documents in %i requests", async (count, requests) => {
    held = documents(count);
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(idsOf(held));
    expect(lists).toHaveLength(requests);
  });

  test("sends the address that a page names as its next, whatever keys it holds", async () => {
    const next = "/api/v2/artifacts?page_token=a%2Bb==&limit=7&issue=none&project=DSP";
    answerList = (list) =>
      Response.json({ items: [document(list)], total: 2, next: list === 1 ? next : null });
    expect(idsOf(await client().listProjectDocuments("DSP"))).toEqual(["id-1", "id-2"]);
    expect(lists[1]).toBe(next);
  });

  test("fails with the error of a later page", async () => {
    held = documents(450);
    answerList = (list) =>
      list === 2
        ? Response.json({ code: "INTERNAL", error: "refused" }, { status: 500 })
        : undefined;
    await expect(client().listProjectDocuments("DSP")).rejects.toMatchObject({
      name: "DispatchServiceError",
      status: 500,
      message: "refused",
    });
    expect(lists).toHaveLength(2);
  });

  test("asks for no further page once the command is stopped", async () => {
    held = documents(450);
    const command = new AbortController();
    answerList = (list) => {
      if (list === 2) command.abort(new Error("the command was stopped"));
      return undefined;
    };
    await expect(client(command.signal).listProjectDocuments("DSP")).rejects.toThrow(
      "the command was stopped"
    );
    expect(lists).toHaveLength(2);
  });
});
