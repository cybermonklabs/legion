import { expect, test } from "bun:test";
import { statSync } from "node:fs";
import type { CDPSession, Page, Request } from "@playwright/test";

import { failures } from "./shot";
import { eachSize, useShotFixture } from "./shot-fixture";
import { LIMITS, type Pages, SIZES, shoot } from "./shot-page";

const fixture = useShotFixture();

test("a page without the live socket fails at each size, old form 1", async () => {
  const settleMs = LIMITS.settleMs;
  LIMITS.settleMs = 2_000;
  try {
    expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
      eachSize("the live socket /ws/live did not open")
    );
  } finally {
    LIMITS.settleMs = settleMs;
  }
}, 60_000);

test("a page without the live socket fails at each size, new form 1", async () => {
  const stuckMs = LIMITS.stuckMs;
  LIMITS.stuckMs = 2_000;
  try {
    expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
      eachSize("the live socket /ws/live did not open")
    );
  } finally {
    LIMITS.stuckMs = stuckMs;
  }
}, 60_000);

test("a page without the live socket fails at each size, old form 2", async () => {
  const settleMs = LIMITS.settleMs;
  LIMITS.settleMs = 2_000;
  try {
    expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
      eachSize("the live socket /ws/live did not open")
    );
  } finally {
    LIMITS.settleMs = settleMs;
  }
}, 60_000);

test("a page without the live socket fails at each size, new form 2", async () => {
  const stuckMs = LIMITS.stuckMs;
  LIMITS.stuckMs = 2_000;
  try {
    expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
      eachSize("the live socket /ws/live did not open")
    );
  } finally {
    LIMITS.stuckMs = stuckMs;
  }
}, 60_000);

test("a page without the live socket fails at each size, old form 3", async () => {
  const settleMs = LIMITS.settleMs;
  LIMITS.settleMs = 2_000;
  try {
    expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
      eachSize("the live socket /ws/live did not open")
    );
  } finally {
    LIMITS.settleMs = settleMs;
  }
}, 60_000);

test("a page without the live socket fails at each size, new form 3", async () => {
  const stuckMs = LIMITS.stuckMs;
  LIMITS.stuckMs = 2_000;
  try {
    expect(failures(await fixture.shot("/no-socket.html"))).toEqual(
      eachSize("the live socket /ws/live did not open")
    );
  } finally {
    LIMITS.stuckMs = stuckMs;
  }
}, 60_000);
