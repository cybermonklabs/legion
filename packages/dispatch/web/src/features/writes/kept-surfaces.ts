import type { Writes } from "./write-store";

/** One hook instance drawn for a subject (`useKeyedWrite`'s `drawnFor`), as the registry holds
 *  it: the keys of its own presses, which grow as it presses and which the registry reads as they
 *  are. Its identity is its place in the registry. */
export interface KeptSurface {
  readonly ownKeys: ReadonlySet<string>;
}

/** The instances drawn for one subject, in the order each joined it, and the number that names
 *  this membership (`KeptSurfaces.version`). */
interface Joined {
  version: number;
  readonly surfaces: KeptSurface[];
}

/**
 * The hook instances drawn for each subject, in the order each joined it, so a write a reload
 * ended without Dispatch's verdict (`KeptSurfaceWrite`) is one alert however many surfaces a page
 * draws for its subject: the issue page draws an open ask twice, as its turn in the Conversation
 * and its card in the review margin, and both are drawn for `answer:<ask id>`. The first instance
 * that joined a subject and is still drawn for it shows its kept write, and the next one does once
 * it leaves; none shows a write an instance drawn for it pressed, which that instance says through
 * its own error (`stoppedNote`).
 */
export class KeptSurfaces {
  readonly #subjects = new Map<string, Joined>();
  readonly #listeners = new Set<() => void>();
  #changes = 0;

  readonly subscribe = (listener: () => void): (() => void) => {
    this.#listeners.add(listener);
    return () => this.#listeners.delete(listener);
  };

  /** A number that changes each time an instance joins `subject` or leaves it, `0` while none is
   *  drawn for it: what a selection of the subject's kept write is made again by. */
  readonly version = (subject: string): number => this.#subjects.get(subject)?.version ?? 0;

  /** Joins `surface` to `subject`, behind every instance drawn for it already; the function
   *  returned lets it go. */
  join(subject: string, surface: KeptSurface): () => void {
    let joined = this.#subjects.get(subject);
    if (joined === undefined) {
      joined = { surfaces: [], version: 0 };
      this.#subjects.set(subject, joined);
    }
    joined.surfaces.push(surface);
    this.#changed(joined);
    return () => {
      const at = this.#subjects.get(subject);
      const index = at?.surfaces.indexOf(surface) ?? -1;
      if (at === undefined || index === -1) return;
      at.surfaces.splice(index, 1);
      if (at.surfaces.length === 0) this.#subjects.delete(subject);
      this.#changed(at);
    };
  }

  /** Whether `surface` is the one instance that shows the kept write of `subject`: the first
   *  that joined it and is still drawn for it, or, before `surface` has joined, where no instance
   *  is drawn for it. */
  shows(subject: string, surface: KeptSurface): boolean {
    const first = this.#subjects.get(subject)?.surfaces[0];
    return first === undefined || first === surface;
  }

  /** Whether an instance drawn for `subject` pressed the write it pressed under `key`. */
  pressed(subject: string, key: string): boolean {
    return this.#subjects.get(subject)?.surfaces.some((each) => each.ownKeys.has(key)) ?? false;
  }

  #changed(joined: Joined): void {
    this.#changes += 1;
    joined.version = this.#changes;
    for (const listener of this.#listeners) listener();
  }
}

const registries = new WeakMap<Writes, KeptSurfaces>();

/** The instances drawn for each subject over the writes `writes` holds: one registry per store. */
export function keptSurfacesOf(writes: Writes): KeptSurfaces {
  let surfaces = registries.get(writes);
  if (surfaces === undefined) {
    surfaces = new KeptSurfaces();
    registries.set(writes, surfaces);
  }
  return surfaces;
}
