/**
 * The group id of the checks that serve no statement (design part 5.3): their index line's,
 * their heading line's and, once the view draws its groups, their group's. A file of its own,
 * importing nothing, so that the group's address (`issue-address.ts`'s `#no-statement`) names it
 * without reaching the view's model: `verification-index.ts` reads `verification-states.ts` and
 * `statement-state.ts`, which read the issue's tree, and the Dashboard's chunks, which read the
 * address, hold no module of the tree (`web/scripts/today-chunks.ts`, rule 2).
 */
export const NO_STATEMENT_GROUP = "no-statement";
