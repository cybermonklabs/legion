import type { CreationHoldShown } from "./dispatch-api-limits";
import type { components, paths } from "./dispatch-api-v2";

/**
 * What holds the creation hold's hand-written tagged form, `CreationHoldShown`, to the two forms
 * the server's `/api/v2` document declares for it: the answer of `GET /api/v2/block-schema/creation`
 * and the `held` of a `409 CREATION_HELD`. Go writes both from one `creationhold.Shown`, and the
 * document declares each where it stands rather than under the hand-written name, so this check,
 * compiled and never run, is what reds the typecheck when a regeneration moves either form away
 * from the type a page or a tool reads it as: a state, a field or a cause the type does not hold.
 */
type CreationHoldAnswer =
  paths["/api/v2/block-schema/creation"]["get"]["responses"][200]["content"]["application/json"];
type CreationHeldHold = components["schemas"]["CreationHeldError"]["held"];

/** `true` when every value the document declares is a `CreationHoldShown`. The tuples keep the
 *  comparison from distributing over a union member. */
type ReadAsShown<Declared> = [Declared] extends [CreationHoldShown] ? true : false;

type EveryFormIsShown<Checks extends [true, true]> = Checks;

export type CreationHoldFormsAreCreationHoldShown = EveryFormIsShown<
  [ReadAsShown<CreationHoldAnswer>, ReadAsShown<CreationHeldHold>]
>;
