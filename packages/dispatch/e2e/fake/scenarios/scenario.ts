import type { Endpoint } from "../endpoint";
import type { World } from "../world";

export interface Scenario {
  readonly description: string;
  readonly endpoints: readonly Endpoint[];
  readonly world: World;
  readonly start: string;
}
