export interface Asked {
  readonly at: number;
  readonly continues: string | undefined;
  readonly said: readonly string[];
}

export interface TurnFacts {
  readonly lost: readonly Asked[];
  readonly runs: ReadonlyMap<string, Asked>;
  readonly since: number;
}

export interface Heard {
  readonly lostAbove: number;
  readonly notCarried: readonly string[];
  readonly said: readonly string[];
}

export const NO_FACTS: TurnFacts = { lost: [], runs: new Map(), since: 0 };

interface Link {
  readonly asked: Asked;
  readonly id: string | undefined;
}

export function runOf(facts: TurnFacts, at: number): string | undefined {
  for (const [id, run] of facts.runs) if (run.at === at) return id;
  return undefined;
}

function sameWords(one: Asked, other: Asked): boolean {
  return one.said.join("\n") === other.said.join("\n");
}

const UNSENT_HERE: Asked = { at: Number.NEGATIVE_INFINITY, continues: undefined, said: [] };

function chainOf(facts: TurnFacts, asked: Asked, id: string | undefined, waits?: Asked): Link[] {
  const chain: Link[] = [{ asked, id }];
  let next = asked.continues;
  if (waits !== undefined) {
    const ran = runOf(facts, waits.at);
    next = ran ?? waits.continues;
    if (ran === undefined && !facts.lost.some((one) => one.at === waits.at)) {
      chain.push({ asked: waits, id: undefined });
    }
  }
  while (next !== undefined && !chain.some((link) => link.id === next)) {
    const run = facts.runs.get(next);
    if (run === undefined) {
      // A run this card did not send, such as the question the bar gave the panel, is still the
      // run the words continue: it is in the chain, though its words and the runs before it are
      // not known here.
      chain.push({ asked: UNSENT_HERE, id: next });
      break;
    }
    chain.push({ asked: run, id: next });
    next = run.continues;
  }
  return chain;
}

function resends(facts: TurnFacts, one: Asked): boolean {
  const run = one.continues === undefined ? undefined : facts.runs.get(one.continues);
  return run !== undefined && sameWords(run, one);
}

export function heardOf(
  facts: TurnFacts,
  shown: { readonly asked: Asked; readonly id?: string; readonly waits?: Asked },
  above: readonly string[] = []
): Heard {
  const chain = chainOf(facts, shown.asked, shown.id, shown.waits);
  const cut = chain.findIndex((link) => link.id !== undefined && above.includes(link.id));
  const own = (cut === -1 ? chain : chain.slice(0, cut)).reverse();
  const said = own
    .filter((link, at) => at === 0 || !sameWords(link.asked, (own[at - 1] as Link).asked))
    .flatMap((link) => link.asked.said);
  const aboveAt = Math.max(
    facts.since,
    ...above.map((one) => (facts.runs.get(one)?.at ?? Number.NEGATIVE_INFINITY) + 1)
  );
  const inChain = new Set(chain.map((link) => link.asked.at));
  const notCarried: string[] = [];
  for (const one of [...facts.lost, ...facts.runs.values()].sort((a, b) => a.at - b.at)) {
    if (one.at < aboveAt || one.at >= shown.asked.at || inChain.has(one.at)) continue;
    if (resends(facts, one)) continue;
    for (const words of one.said) {
      const later = chain.some((link) => link.asked.at > one.at && link.asked.said.includes(words));
      if (!later && !notCarried.includes(words)) notCarried.push(words);
    }
  }
  // The turns shown above a run this card did not send are the turns that run continued, as the
  // conversation it came from holds them: the words carry them with it.
  const last = chain.at(-1);
  const unsentAt =
    last?.asked === UNSENT_HERE && last.id !== undefined ? above.indexOf(last.id) : -1;
  return {
    lostAbove: above.filter((one, at) => at > unsentAt && !chain.some((link) => link.id === one))
      .length,
    notCarried,
    said,
  };
}
