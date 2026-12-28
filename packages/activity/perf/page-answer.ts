import assert from "node:assert/strict";
import { setTimeout as turn } from "node:timers/promises";
import { activityAddress, readAddress } from "../web/src/address";
import type { FirstRead } from "../web/src/surface";

/**
 * Checks the HTML answer for a page's address against the built index.html, as the server sends
 * it (server/assets.ts): the built file with exactly one script inserted first in its head, which
 * starts the page's own first read for that address and nothing else. The expected read is the one
 * the page's `FirstRead` builds from the address (web/src/address.ts), as the page sends it. The
 * script runs here with a stand-in `fetch`, so the check reads what it starts, not how it is
 * written. Returns that read.
 */
export async function verifyPageAnswer(
  answer: string,
  built: string,
  page: FirstRead,
  address: URL
): Promise<string> {
  const asked = `${address.pathname}${address.search}`;
  const head = /<head[^>]*>/i.exec(built);
  assert.ok(head, "The built index.html has no head");
  const before = built.slice(0, head.index + head[0].length);
  const after = built.slice(before.length);
  assert.ok(
    answer.length > built.length && answer.startsWith(before) && answer.endsWith(after),
    `The HTML answer for ${asked} is not the built index.html with one insertion first in its head`
  );
  const inserted = answer.slice(before.length, answer.length - after.length);
  // The server writes "<" in an address as \u003c, so one script element holds no other "<".
  const script = /^<script>([^<]+)<\/script>$/.exec(inserted)?.[1];
  assert.ok(
    script,
    `The HTML answer for ${asked} inserts something other than one script: ${inserted.slice(0, 300)}`
  );
  const started: string[] = [];
  Function(
    "window",
    "fetch",
    script
  )({}, (read: string) => {
    started.push(read);
    return Promise.resolve();
  });
  await turn(0);
  const { selection, queryParameters } = readAddress(
    address.pathname,
    address.search,
    page.queryParameters
  );
  const read = selection && page.read(selection, queryParameters);
  assert.ok(read, `The page sends no first read for ${asked}`);
  const expected = activityAddress(read);
  assert.deepEqual(
    started,
    [expected],
    `The HTML answer's script for ${asked} must start the page's first read and no other`
  );
  return expected;
}
