import { expect, test } from "bun:test";
import { closeSync, mkdtempSync, openSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { settled } from "@legion/test-fixtures/wait";
import { tryFileLock } from "../file-lock";
import { isPlaceTaken, takePlace } from "../listen-place";

const root = temporaryDirectory("listen-place-");
const session = () => mkdtempSync(join(root, "session-"));

const HOLDER = `
  const { takePlace } = await import(${JSON.stringify(join(import.meta.dir, "../listen-place.ts"))});
  await takePlace(process.argv[1], "listen");
  console.log("taken");
  setInterval(() => {}, 1_000);
`;

test("another process has the place until it dies, however it dies", async () => {
  const directory = session();
  const holder = Bun.spawn([process.execPath, "-e", HOLDER, directory], { stdout: "pipe" });
  const lines = holder.stdout.getReader();
  try {
    await settled("the other process to take the place", lines.read());
    expect(isPlaceTaken(directory, "listen")).toBe(true);
    expect(await takePlace(directory, "listen")).toEqual({ pid: String(holder.pid) });
    expect(isPlaceTaken(directory, "listen-next")).toBe(false);
  } finally {
    holder.kill("SIGKILL");
    await holder.exited;
  }
  expect(isPlaceTaken(directory, "listen")).toBe(false);
  const place = await takePlace(directory, "listen");
  if ("pid" in place) throw new Error(`process ${place.pid} has the place`);
  expect(readFileSync(join(directory, "listen.pid"), "utf8")).toBe(String(process.pid));
  place.leave();
});

test.each(["", "1", "no number"])(
  "a file with %j and no lock on it blocks no start",
  async (text) => {
    const directory = session();
    writeFileSync(join(directory, "listen.pid"), text);
    const place = await takePlace(directory, "listen");
    expect("pid" in place).toBe(false);
    if ("leave" in place) place.leave();
  }
);

test("one of two starts at once has the place", async () => {
  const directory = session();
  const places = await Promise.all([
    takePlace(directory, "listen"),
    takePlace(directory, "listen"),
  ]);
  expect(places.filter((place) => "leave" in place)).toHaveLength(1);
  for (const place of places) if ("leave" in place) place.leave();
});

test("a look at the place at the same moment does not stop a start", async () => {
  const directory = session();
  const look = openSync(join(directory, "listen.pid"), "a", 0o600);
  expect(tryFileLock(look)).toBe(true);
  const start = takePlace(directory, "listen");
  closeSync(look);
  const place = await start;
  if ("pid" in place) throw new Error(`refused for process ${place.pid}`);
  place.leave();
});
