# neutral.sh: a copy of the changed source with the four repairs taken back, in zz/neutral
D=zz/neutral; rm -rf $D; mkdir -p $D && cp -r src $D/src && rm -rf $D/src/__tests__
bun - <<'T'
import { readFileSync, writeFileSync } from "node:fs";
const D = "zz/neutral/src/native/";
const sub = (file: string, from: string | RegExp, to: string) => {
  const s = readFileSync(D + file, "utf8");
  const n = s.replace(from, () => to);
  if (n === s) throw new Error(`nothing changed in ${file}: ${from}`);
  writeFileSync(D + file, n);
};
sub("session.ts", "for (const { wait } of waits)", "for (const { wait, blockedAt } of waits)");
sub("session.ts", "wait?.missingSince ?? Infinity", "wait?.missingSince ?? blockedAt ?? Infinity");
sub("session.ts", "wait?.since ?? Infinity", "wait?.since ?? blockedAt ?? Infinity");
sub("session-calls.ts", /mail:\s+readWanted/, "mail: isSignInOwed(follows) || readWanted");
sub("session-calls.ts", "return state.refusals.pending.size > 0 || hasReceipt(state);", 'return state.refusals.pending.size > 0 || state.attempts.some(({ kind }) => kind === "receipt") || hasReceipt(state);');
sub("session-calls.ts", '    if (turn.state.mailbox.reading === "again") return;\n', "");
T
