/** What shells held when they were copied: each name's value, `undefined` where it was dropped. */
interface Layer<V> {
  readonly held: ReadonlyMap<string, V | undefined>;
  readonly below: Layer<V> | undefined;
  readonly depth: number;
}

/** The most layers a name is looked for in before a copy makes one of them all. */
const mostLayers = 16;

/** A shell's variables or functions by name. A copy shares what was held when it was made, so a
 *  branch costs what it changes, not what it holds. */
export class Names<V extends object> {
  private own = new Map<string, V | undefined>();
  private below: Layer<V> | undefined;

  get(name: string): V | undefined {
    if (this.own.has(name)) return this.own.get(name);
    for (let layer = this.below; layer !== undefined; layer = layer.below)
      if (layer.held.has(name)) return layer.held.get(name);
    return undefined;
  }

  set(name: string, value: V | undefined): void {
    this.own.set(name, value);
  }

  names(): string[] {
    const names = new Set(this.own.keys());
    for (let layer = this.below; layer !== undefined; layer = layer.below)
      for (const name of layer.held.keys()) names.add(name);
    return [...names].filter((name) => this.get(name) !== undefined);
  }

  copy(): Names<V> {
    if (this.own.size > 0) {
      const depth = (this.below?.depth ?? 0) + 1;
      this.below =
        depth > mostLayers
          ? {
              held: new Map(this.names().map((name) => [name, this.get(name)])),
              below: undefined,
              depth: 1,
            }
          : { held: this.own, below: this.below, depth };
      this.own = new Map();
    }
    const copied = new Names<V>();
    copied.below = this.below;
    return copied;
  }

  /** The names that any of `all` changed since the last layer that all of them share: on every
   *  other name they hold the same value. */
  static changed<V extends object>(all: readonly Names<V>[]): Set<string> {
    const holds = (names: Names<V>, wanted: Layer<V>): boolean => {
      for (let layer = names.below; layer !== undefined; layer = layer.below)
        if (layer === wanted) return true;
      return false;
    };
    let shared = all[0]?.below;
    while (shared !== undefined) {
      const layer = shared;
      if (all.every((names) => holds(names, layer))) break;
      shared = shared.below;
    }
    const changed = new Set<string>();
    for (const names of all) {
      for (const name of names.own.keys()) changed.add(name);
      for (let layer = names.below; layer !== shared && layer !== undefined; layer = layer.below)
        for (const name of layer.held.keys()) changed.add(name);
    }
    return changed;
  }
}
