# A cut between the released build's note and the message's line, also where both come within a few milliseconds.
f = "host-records-claude-later-copies.ts"
t = g(f)
t = one(t, '''      const rows = readdirSync(join(host.root, "config", "projects"), { recursive: true })
        .map((name) => join(host.root, "config", "projects", String(name)))
        .filter((file) => file.endsWith(`${host.id}.jsonl`))
        .reduce((sum, file) => sum + matching(readFileSync(file, "utf8"), host.id, words).length, 0);
      record(join(dir, "notes.jsonl"), { count, isBusy, isHeld, mode, id, rows });
      if (rows === 0) {
''', '''      const files = readdirSync(join(host.root, "config", "projects"), { recursive: true })
        .map((name) => join(host.root, "config", "projects", String(name)))
        .filter((file) => file.endsWith(`${host.id}.jsonl`));
      const rows = files.reduce(
        (sum, file) => sum + matching(readFileSync(file, "utf8"), host.id, words).length,
        0
      );
      // A request that the frozen process sent before the freeze can still be on its way to the stand-in.
      await Bun.sleep(SENT_BEFORE_THE_FREEZE_MS);
      const isAsked = model.requests.some(({ input }) => JSON.stringify(input).includes(words));
      const isCut = rows > 0 && !isAsked;
      if (isCut) for (const file of files) endBeforeTheRow(file, host.id, words);
      record(join(dir, "notes.jsonl"), { count, isBusy, isHeld, mode, id, rows, isAsked, isCut });
      if (rows === 0 || isCut) {
''')
t = one(t, '''/** A session on the released build for `killedAtTheTake`, with what that build notes of a person's message. */
''', '''const SENT_BEFORE_THE_FREEZE_MS = 500;

/** Leaves a frozen session's transcript as a kill just before the message's row would have left it. */
function endBeforeTheRow(file: string, session: string, words: string): void {
  let end = 0;
  for (const line of readFileSync(file, "utf8").split("\\n")) {
    if (matching(line, session, words).length > 0) {
      truncateSync(file, end);
      return;
    }
    end += Buffer.byteLength(line) + 1;
  }
}

/** A session on the released build for `killedAtTheTake`, with what that build notes of a person's message. */
''')
fs = [line for line in t.splitlines() if 'from "node:fs"' in line]
assert len(fs) == 1, fs
print(fs[0])
names = fs[0][fs[0].index("{") + 1 : fs[0].index("}")].split(",")
names = sorted({name.strip() for name in names if name.strip()} | {"truncateSync"})
t = one(t, fs[0], "import { " + ", ".join(names) + ' } from "node:fs";')
n9[LB + f] = t
