import { expect, test } from "bun:test";
import { bearerCredential } from "../bearer";
import { DispatchClient } from "../dispatch-http";

function reader(answers: unknown[]) {
  const seen: URL[] = [];
  const fetchImpl = Object.assign(async (input: RequestInfo | URL) => {
    seen.push(new URL(String(input)));
    return Response.json(answers.shift());
  }, { preconnect: fetch.preconnect }) as typeof fetch;
  return { client: new DispatchClient("http://dispatch.test", bearerCredential("fixture"), fetchImpl), seen };
}

test("an issue's merged head is selected by its source branch", async () => {
  const merged = "1".repeat(40);
  const { client, seen } = reader([{ key: "DSP-1", resolved_repo: "acme/widgets", pull_request_heads: [
    { repo: "acme/widgets", number: 20, head_ref: "legion/DSP-1.b", state: "merged", head_sha: "2".repeat(40) },
    { repo: "acme/other", number: 25, head_ref: "legion/DSP-1.a", state: "merged", head_sha: "3".repeat(40) },
    { repo: "ACME/Widgets", number: 30, head_ref: "legion/DSP-1.a", state: "merged", head_sha: merged },
  ] }]);
  await expect(client.issueMergedHead("DSP-1", "legion/DSP-1.a")).resolves.toBe(merged);
  expect(seen[0]?.pathname).toBe("/api/v2/issues/DSP-1");
  expect(seen[0]?.searchParams.get("include")).toBe("pull_request_heads");
  expect(seen[0]?.searchParams.get("exclude")).toBe("artifacts");
});

test("a missing Dispatch pull request answer is not an empty result", async () => {
  const { client } = reader([{ key: "DSP-1" }, { key: "DSP-1", pull_request_heads: [] }]);
  await expect(client.issueMergedHead("DSP-1", "legion/DSP-1")).rejects.toThrow("did not return pull request heads");
  await expect(client.issueMergedHead("DSP-1", "legion/DSP-1")).resolves.toBeUndefined();
});

test("two different merged heads for one branch are not a push instruction", async () => {
  const { client } = reader([{ key: "DSP-1", resolved_repo: "acme/widgets", pull_request_heads: [
    { repo: "acme/widgets", number: 20, head_ref: "legion/DSP-1", state: "merged", head_sha: "2".repeat(40) },
    { repo: "acme/widgets", number: 30, head_ref: "legion/DSP-1", state: "merged", head_sha: "3".repeat(40) },
  ] }]);
  await expect(client.issueMergedHead("DSP-1", "legion/DSP-1")).rejects.toThrow("more than one final head");
});
