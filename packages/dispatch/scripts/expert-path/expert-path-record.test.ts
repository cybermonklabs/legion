import { expect, test } from "bun:test";
import { FORMATS } from "./expert-path-record";

const V1_LISTS = ["/api/v1/issues/{key}/comments", "/api/v1/artifacts/{id}/comments"];
const MESSAGES = [
  "/api/v1/asks/{id}",
  "/api/v1/issues/{key}/comments",
  "/api/v1/issues/{key}/messages",
  "/api/v1/artifacts/{id}/comments",
  "/api/v1/agents/{session_id}/messages",
];
const AGENT_MESSAGES = "/api/v1/agents/{session_id}/messages";
const AGENT_COMMENTS = "/api/v2/agents/{session_id}/comments";

test.each([
  ["4", MESSAGES, AGENT_MESSAGES],
  ["5", MESSAGES, AGENT_MESSAGES],
  ["6", [...MESSAGES, "/api/v1/comments/{id}"], AGENT_MESSAGES],
  [
    "7",
    [...MESSAGES, "/api/v1/comments/{id}", "/api/v1/issues/{key}/messages/{id}"],
    AGENT_MESSAGES,
  ],
  [
    "8",
    ["/api/v1/asks/{id}", "/api/v1/comments/{id}", ...V1_LISTS, AGENT_COMMENTS],
    AGENT_COMMENTS,
  ],
  [
    "9",
    ["/api/v1/asks/{id}", "/api/v2/comments/{id}", ...V1_LISTS, AGENT_COMMENTS],
    AGENT_COMMENTS,
  ],
  ["10", ["/api/v1/asks/{id}", "/api/v2/comments/{id}", AGENT_COMMENTS], AGENT_COMMENTS],
] as const)(
  "a stored report of format %s holds the server times of the addresses that its page called",
  (format, opens, send) => {
    const steps = FORMATS.get(format)?.steps;

    expect(steps?.["inbox-open"]?.serverParts).toEqual(opens.map((path) => `Server GET ${path}`));
    expect(steps?.["live-send"]?.serverParts).toEqual([`Server POST ${send}`]);
    for (const step of ["issue-a-comment", "issue-b-comment"]) {
      expect(steps?.[step]?.serverParts).toEqual(["Server POST /api/v1/issues/{key}/comments"]);
    }
  }
);

test("the newest report format has its server addresses in the table above", () => {
  expect([...FORMATS.keys()].at(-1)).toBe("10");
});
