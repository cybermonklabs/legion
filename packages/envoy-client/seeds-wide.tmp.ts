import { searchServiceOrders } from "./test/native/session-mail/service-order-search";

const [from, count, mode, ms] = process.argv.slice(2);
const stop = performance.now() + Number(ms);
let played = 0;
let undecided = 0;
let finds = 0;
for (
  let seed = Number(from);
  seed < Number(from) + Number(count) && performance.now() < stop;
  seed += 1
) {
  played += 1;
  try {
    undecided += (await searchServiceOrders({ seed, count: 1, steps: 48, mode: mode as "public" }))
      .undecided;
  } catch (error) {
    finds += 1;
    const said = String(error);
    const reduced = JSON.parse(said.slice(said.indexOf("reduced=") + 8));
    const line = reduced.map((e: Record<string, unknown>) => {
      const { kind, stores, fresh, checkpoint, ...rest } = e as {
        kind: string;
        stores?: string[];
        fresh?: string[];
        checkpoint?: number;
      };
      return kind === "restore"
        ? `restore ${checkpoint} ${stores} fresh:${fresh}`
        : [kind, ...Object.values(rest)].join(" ").replace("notifications.dispatch.", "");
    });
    const check = [
      ...said.slice(0, said.indexOf("events=")).matchAll(/"(?:check|detail)": "(.*)"/g),
    ]
      .map((m) => m[1])
      .join(" | ");
    console.log(`${seed} ${check}\n   ${line.join("; ")}`);
  }
}
console.log(`played ${played} undecided ${undecided} finds ${finds} ${mode}`);
