/**
 * The fixed CPU work unit a timed Job runs before its browser starts and after its last press
 * (inbox-open-press.md, "The timing launch path"). It does the same JavaScript work in V8 on one
 * thread, with no I/O, every time, so its duration says how fast the node ran the press's kind of
 * work at that moment; the record check holds both points to the bound the run terms post, since
 * a node of the pinned machine type can still run the same product at half the speed of another.
 *
 *   node packages/dispatch/e2e/acceptance/timing-calibration.mjs
 *
 * prints {"ms": <the median run's milliseconds>, "runs": [<each run's milliseconds>],
 * "check": <the work's result>}, `check` the same on every node.
 */

const RUNS = 5;
const ITEMS = 20_000;

/** Builds, copies through JSON, sorts and counts a fixed set of records; returns a checksum. */
function unit() {
  let state = 0x9e3779b9;
  const next = () => {
    state ^= state << 13;
    state >>>= 0;
    state ^= state >>> 17;
    state ^= state << 5;
    state >>>= 0;
    return state;
  };
  const items = [];
  for (let index = 0; index < ITEMS; index += 1) {
    items.push({
      id: next().toString(36),
      score: next() % 1000,
      words: [next().toString(16), next().toString(16), next().toString(16)],
    });
  }
  const copy = JSON.parse(JSON.stringify(items));
  copy.sort((a, b) => a.score - b.score || (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
  const counts = new Map();
  for (const item of copy) {
    for (const word of item.words) {
      const key = word.slice(0, 2);
      counts.set(key, (counts.get(key) ?? 0) + 1);
    }
  }
  let check = 0;
  for (const [key, count] of counts) check = (check * 31 + key.charCodeAt(0) * count) >>> 0;
  return check;
}

const runs = [];
let check = 0;
for (let run = 0; run < RUNS; run += 1) {
  const started = performance.now();
  check = unit();
  runs.push(Math.round((performance.now() - started) * 10) / 10);
}
const median = [...runs].sort((a, b) => a - b)[Math.floor(RUNS / 2)];
console.log(JSON.stringify({ check, ms: median, runs }));
