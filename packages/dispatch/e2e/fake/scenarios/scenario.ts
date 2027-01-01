import type { Endpoint } from "../endpoint";
import type { World } from "../world";

/** One fake Dispatch: the endpoints that answer, the world they answer from, and the page the
 *  dev loop opens first. */
export interface Scenario {
  readonly description: string;
  readonly endpoints: readonly Endpoint[];
  readonly world: World;
  readonly start: string;
}
