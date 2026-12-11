import { expect, test } from "bun:test";

import {
  type DetailsRecord,
  type DetailsResource,
  judgeDetailsOpening,
} from "../issue-page-details-ack";

const CLICK = 1_000;
const LOG = "/api/v1/issues/CORE-1/events";
const STEPS = "/api/v1/issues/CORE-1/steps";
const HANDOFFS = "/api/v1/issues/CORE-1/handoffs";

function resource(path: string, sentAfter: number, answeredAfter: number): DetailsResource {
  return {
    initiator: "fetch",
    path,
    responseEnd: CLICK + answeredAfter,
    startTime: CLICK + sentAfter,
  };
}

/** A busy acknowledgment at 16 ms and a drawn frame one millisecond after each answer, so
 *  request-clock cases cannot fail because of an acknowledgment or answer-to-draw delay. */
function record(resources: readonly DetailsResource[]): DetailsRecord {
  const answers = resources.map((read) => read.responseEnd).sort((left, right) => left - right);
  return {
    armedAt: CLICK - 100,
    changes: answers,
    click: { timeStamp: CLICK },
    events: [{ duration: 16, interactionId: 1, name: "click", startTime: CLICK }],
    frames: [
      { at: CLICK + 16, busy: true, historyDrawn: false, open: true },
      ...answers.map((at) => ({ at: at + 1, busy: false, historyDrawn: true, open: true })),
    ],
    longFrames: null,
    resources,
  };
}

test("an earlier answer does not reset a dependent request's original-click deadline", () => {
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(STEPS, 201, 210)]),
    new Set()
  );

  expect(reading.requests[1]).toMatchObject({
    after: LOG,
    afterDelay: 11,
    delay: 201,
    judged: true,
    path: STEPS,
  });
  expect(reading.errors).toEqual([`${STEPS} was sent 201 ms after click`]);
});

test("every later request is timed from the click even when each follows a recent answer", () => {
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(STEPS, 201, 210), resource(HANDOFFS, 220, 230)]),
    new Set()
  );

  expect(reading.requests.map(({ afterDelay, delay }) => ({ afterDelay, delay }))).toEqual([
    { afterDelay: 10, delay: 10 },
    { afterDelay: 11, delay: 201 },
    { afterDelay: 10, delay: 220 },
  ]);
  expect(reading.errors).toEqual([
    `${STEPS} was sent 201 ms after click`,
    `${HANDOFFS} was sent 220 ms after click`,
  ]);
});

test("a dependent request sent exactly 200 ms after the click still meets the bound", () => {
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(STEPS, 200, 210)]),
    new Set()
  );

  expect(reading.requests[1]).toMatchObject({ after: LOG, afterDelay: 10, delay: 200 });
  expect(reading.errors).toEqual([]);
});

test("load-time paths and repeated catch-up reads remain outside the opening's request set", () => {
  const background = "/api/v1/user-state";
  const reading = judgeDetailsOpening(
    record([resource(LOG, 10, 190), resource(background, 250, 260), resource(LOG, 300, 310)]),
    new Set([background])
  );

  expect(reading.requests.map(({ judged, passedOver }) => ({ judged, passedOver }))).toEqual([
    { judged: true, passedOver: undefined },
    { judged: false, passedOver: "sent before the press" },
    { judged: false, passedOver: "sent again since the press" },
  ]);
  expect(reading.errors).toEqual([]);
});
