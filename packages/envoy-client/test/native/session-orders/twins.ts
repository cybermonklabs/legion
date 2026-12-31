import { EVENTS, play } from "./events";
import { ranked } from "./ranked";
import { branches, type Share } from "./search";
import { type StartName, startAt } from "./starts";
import { wayOutAlone } from "./way-out";
import { World } from "./world";

export interface Twins {
  readonly pairs: number;
  readonly runs: number;
  readonly different: readonly string[];
}

function runOf(from: World, event?: (typeof EVENTS)[number]): string {
  const world = new World(from);
  world.outward = [];
  if (event !== undefined && !play(world, event)) return "it cannot come";
  if (world.judge.faults.length === 0) wayOutAlone(world);
  return ranked([world.outward.map(inItsMailbox), world.judge.faults], from.now);
}

/** @internal The numbers of two mailboxes are never compared, so each stands under the name of its own. */
function inItsMailbox(step: unknown): unknown {
  const { request, ...rest } = step as { readonly request?: Record<string, unknown> };
  if (request?.mailbox_id === undefined) return step;
  const { after, reach, places, seq, ...others } = request;
  const numbers = Object.entries({ after, reach, places, seq });
  return {
    ...rest,
    request: others,
    ...Object.fromEntries(numbers.map(([key, value]) => [`${key}@${request.mailbox_id}`, value])),
  };
}

/** @internal Takes each `every`th pair of states that the search holds for one, though two orders led to them. Every event
 * is played from both, and then the whole way out: what goes out to the service and to the host has to be the same. The
 * way out holds more states for one, so its pairs are taken too. Of all pairs, which `pairs` counts, one part is played. */
export function compareTwins(
  start: StartName,
  depth: number,
  every: number,
  { part, of }: Share = { part: 1, of: 1 }
): Twins {
  const first = { world: startAt(start), order: [] };
  const seen = new Map<string, { readonly world: World; readonly text: string }>();
  const healed = new Map<string, { readonly world: World; readonly text: string }>();
  const different: string[] = [];
  let met = 0;
  let pairs = 0;
  let runs = 0;
  let front: { readonly world: World; readonly order: readonly (typeof EVENTS)[number][] }[] = [
    first,
  ].filter(({ world }) => world.judge.faults.length === 0);
  const compare = (one: World, other: World, about: string, event?: (typeof EVENTS)[number]) => {
    runs += 1;
    if (runOf(one, event) !== runOf(other, event))
      different.push(`${about} → ${event ?? "healed"}`);
  };
  for (let level = 1; level <= depth; level += 1) {
    const next: typeof front = [];
    for (const before of front) {
      for (const { world: branch, order } of branches(before)) {
        if (branch.judge.faults.length > 0) continue;
        const world = new World(branch);
        const about = order.join(" → ");
        const text = world.key();
        const twin = seen.get(text);
        if (twin !== undefined) {
          met += 1;
          if (met % every !== 0) continue;
          pairs += 1;
          if (pairs % of !== part - 1) continue;
          for (const event of EVENTS) compare(twin.world, world, `${twin.text} = ${about}`, event);
          continue;
        }
        seen.set(text, { world, text: about });
        next.push({ world, order });
        const key = world.key(true);
        const kin = healed.get(key);
        if (kin === undefined) healed.set(key, { world, text: about });
        else {
          met += 1;
          if (met % every !== 0) continue;
          pairs += 1;
          if (pairs % of !== part - 1) continue;
          compare(kin.world, world, `${kin.text} = ${about}`);
        }
      }
    }
    front = next;
  }
  return { pairs, runs, different };
}
