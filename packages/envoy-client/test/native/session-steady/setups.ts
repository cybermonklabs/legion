import { PARTS, type Part, type Setup } from "./play";

const ALL: readonly Part[] = ["list", "mail", "receipt", "refuse", "heartbeat", "word", "start"];
const ANSWERS: readonly Part[] = ["list", "mail", "receipt", "refuse"];

/** @internal The starts from which a `list` goes for another reason each. */
export const LIST_STARTS = ["right", "a follow", "a removal by heartbeat"];

const namesOf = (part: Part): readonly string[] =>
  Object.keys(PARTS[part]).filter((name) => name !== "right");

/** @internal A copy is refused only where the host never takes it. */
const played = (setup: Setup): Setup =>
  setup.refuse === undefined || setup.word !== undefined ? setup : { ...setup, word: ["never"] };

const fromEach = (part: Part, setup: Setup): readonly Setup[] =>
  part === "list" ? LIST_STARTS.map((start) => ({ ...setup, start: [start] })) : [played(setup)];

/** @internal Each answer, heartbeat, word and start by itself. */
export const alone = (): readonly Setup[] =>
  ALL.flatMap((part) => namesOf(part).flatMap((name) => fromEach(part, { [part]: [name] })));

/** @internal Two answers to the same call in turn. */
export const inTurn = (): readonly Setup[] =>
  ANSWERS.flatMap((part) => {
    const names = ["right", ...namesOf(part)];
    return names.flatMap((first) =>
      names
        .filter((second) => second !== first)
        .flatMap((second) => fromEach(part, { [part]: [first, second] }))
    );
  });

/** @internal Two parts that go wrong side by side. */
export const sideBySide = (): readonly Setup[] =>
  ALL.flatMap((part, index) =>
    ALL.slice(index + 1).flatMap((other) =>
      namesOf(part).flatMap((name) =>
        namesOf(other).map((second) => played({ [part]: [name], [other]: [second] }))
      )
    )
  );

export const textOf = (setup: Setup): string =>
  ALL.flatMap((part) => {
    const names = setup[part];
    return names === undefined ? [] : [`${part}: ${names.join(" / ")}`];
  }).join("; ");
