
f = "host-records-unanswered-records.ts"
t = g(f)
t = one(t, """  rmSync,
  writeSync,
""", """  rmSync,
  statSync,
  writeSync,
""")
t = one(t, """const STAYS_MS = 20_000;
""", """const STAYS_MS = 20_000;
/** A save on a slow disk ends within this time after its last write. */
const SAVED_AFTER_MS = 5_000;
""")
t = one(t, """type Withhold = (session: RecordsHost, old: Mail) => Withheld;
""", """type Withhold = (session: RecordsHost, old: Mail) => Withheld | Promise<Withheld>;
""")
t = one(t, """export const damaged: Withhold = ({ recordsFile }, { delivery }) => {
  const { event_id""", """/** Damages the file only once no save is under way: the end of a save would hide the damage from the host. */
export const damaged: Withhold = async ({ recordsFile }, { delivery }) => {
  await until("the last save of the records to end", async () =>
    Date.now() - statSync(recordsFile).mtimeMs > SAVED_AFTER_MS ? true : undefined
  );
  const { event_id""")
t = one(t, "  const withheld = withhold(session, old);", "  const withheld = await withhold(session, old);")
t = one(t, "  const withheld = damaged(session, old);", "  const withheld = await damaged(session, old);")
n9[LB + f] = t
f = "host-records-codex-notice-turn.ts"
t = g(f)
n9[LB + f] = one(t, "    const withheld = damaged(session, old);", "    const withheld = await damaged(session, old);")
