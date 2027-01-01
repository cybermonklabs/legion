import { describe, expect, test } from "bun:test";

import {
  type ErrorAnswer,
  noErrorAnswers,
  recordErrorAnswer,
  refusalsOf,
} from "./two-builds-answers";

const signIns = { method: "GET", pathname: "/api/v1/signins", status: 410 } as const;
const endedBody = JSON.stringify({ code: "API_V1_ENDED", error: "This route has ended." });

function visited(answers: readonly ErrorAnswer[], releasePage = true) {
  const visit = noErrorAnswers();
  for (const answer of answers) recordErrorAnswer(visit, answer, releasePage);
  return { ended: visit.ended.map(({ route }) => route), refusals: refusalsOf(visit) };
}

describe("the error answers of one visit", () => {
  test.each([
    ["after", [endedBody, null]],
    ["before", [null, endedBody]],
  ])(
    "a 410 whose body went with the page is the ended route's, %s the answer that says so",
    (_, bodies) => {
      expect(visited(bodies.map((body) => ({ ...signIns, body })))).toEqual({
        ended: ["GET /api/v1/signins"],
        refusals: [],
      });
    }
  );

  test.each([
    ["no answer of the visit says that a route ended", { ...signIns }],
    ["another route ended", { ...signIns, pathname: "/api/v1/machine-logins" }],
    ["another method of the route ended", { ...signIns, method: "POST" }],
    ["the status is not 410", { ...signIns, status: 500 }],
  ])("an unread body is a refusal where %s", (where, answer) => {
    const before = where.startsWith("no answer") ? [] : [{ ...signIns, body: endedBody }];
    expect(visited([...before, { ...answer, body: null }]).refusals).toEqual([
      `${answer.method} ${answer.pathname} answered ${answer.status} and its body could not be read`,
    ]);
  });

  test.each([
    ["a problem without a code", JSON.stringify({ error: "gone" }), "with no code"],
    ["a page", "<!doctype html>", "with no code"],
    ["the code of the other API", JSON.stringify({ code: "API_ROUTE_ENDED" }), "API_ROUTE_ENDED"],
  ])("a 410 that holds %s is a refusal beside the ended route", (_, body, said) => {
    expect(
      visited([
        { ...signIns, body: endedBody },
        { ...signIns, body },
      ]).refusals
    ).toEqual([`GET /api/v1/signins answered 410 ${said}`]);
  });

  test("a page of this tree has no ended routes", () => {
    expect(visited([{ ...signIns, body: endedBody }], false)).toEqual({
      ended: [],
      refusals: ["GET /api/v1/signins answered 410 API_V1_ENDED"],
    });
  });
});
