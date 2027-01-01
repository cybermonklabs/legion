import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";

import { NEAR_BAND } from "./clamp-measurer";
import { HandoffBodyLoader } from "./handoff-body-loader";

class HandoffBand {
  readonly #watched = new Map<Element, string>();
  readonly #near = new Set<Element>();
  #observer: IntersectionObserver | undefined;
  #root: Element | null = null;
  #scrolls: AbortController | undefined;
  #reported = false;
  #telling = false;
  #loader: HandoffBodyLoader | undefined;
  #landing: { readonly first: string | undefined } | undefined;

  readonly watch = (id: string, element: Element): (() => void) => {
    this.#watched.set(element, id);
    this.#observer?.observe(element);
    return () => {
      this.#watched.delete(element);
      this.#observer?.unobserve(element);
      if (this.#near.delete(element) || this.#watched.size === 0) this.#tell();
    };
  };

  observeIn(root: Element | null): void {
    if (this.#observer !== undefined && root === this.#root) return;
    this.stop();
    this.#root = root;
    this.#observe();
    this.#scrolls = new AbortController();
    for (const type of ["keydown", "touchmove", "wheel"]) {
      (root ?? window).addEventListener(type, () => this.#loader?.scrolled(), {
        passive: true,
        signal: this.#scrolls.signal,
      });
    }
  }

  stop(): void {
    const reported = this.#reported;
    this.#forget();
    this.#scrolls?.abort();
    this.#scrolls = undefined;
    if (reported) this.#loader?.band([]);
  }

  use(loader: HandoffBodyLoader | undefined): void {
    this.#loader = loader;
    this.#tell();
  }

  landed(first?: string): void {
    if (this.#landing !== undefined) return;
    this.#landing = { first };
    if (this.#observer !== undefined) this.#observe();
  }

  eligibleLeft(ids: readonly string[]): readonly string[] {
    const view =
      this.#root === null
        ? { bottom: window.innerHeight, top: 0 }
        : this.#root.getBoundingClientRect();
    const screen = view.bottom - view.top;
    if (screen <= 0) return ids;
    const bandTop = view.top - screen;
    const bandBottom = view.bottom + screen;
    const eligible = new Set(ids);
    for (const element of this.#near) {
      const id = this.#watched.get(element);
      if (id === undefined || !eligible.has(id)) continue;
      const rect = element.getBoundingClientRect();
      if (rect.height === 0 && rect.width === 0) continue;
      if (rect.top > bandBottom || rect.bottom < bandTop) eligible.delete(id);
    }
    return [...eligible];
  }

  #forget(): void {
    this.#observer?.disconnect();
    this.#observer = undefined;
    this.#near.clear();
    this.#reported = false;
  }

  #observe(): void {
    this.#forget();
    const observer = new IntersectionObserver(
      (entries) => {
        if (observer !== this.#observer) return;
        for (const entry of entries) {
          if (!this.#watched.has(entry.target)) continue;
          if (entry.isIntersecting) this.#near.add(entry.target);
          else this.#near.delete(entry.target);
        }
        this.#reported = true;
        this.#tell();
      },
      { root: this.#root, rootMargin: NEAR_BAND }
    );
    this.#observer = observer;
    for (const element of this.#watched.keys()) observer.observe(element);
    this.#tell();
  }

  #orderedBand(): string[] {
    const near = [...this.#near].sort((one, other) =>
      one.compareDocumentPosition(other) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1
    );
    return near.flatMap((element) => this.#watched.get(element) ?? []);
  }

  #tell(): void {
    if (this.#telling) return;
    this.#telling = true;
    queueMicrotask(() => {
      this.#telling = false;
      if (this.#landing === undefined || this.#observer === undefined) return;
      if (!this.#reported && this.#watched.size > 0) return;
      this.#loader?.band(this.#orderedBand());
      this.#loader?.landed(this.#landing.first);
    });
  }
}

export interface HandoffBodyReads {
  readonly loader: HandoffBodyLoader | undefined;
  readonly watch: HandoffBand["watch"];
}

export function useHandoffBodies(
  issueKey: string,
  open: boolean
): { readonly band: HandoffBand; readonly value: HandoffBodyReads } {
  const client = useQueryClient();
  const [held, setHeld] = useState(() => ({ band: new HandoffBand(), issue: issueKey }));
  let band = held.band;
  if (held.issue !== issueKey) {
    band = new HandoffBand();
    setHeld({ band, issue: issueKey });
  }
  const [loader, setLoader] = useState<HandoffBodyLoader | undefined>(undefined);
  useEffect(() => {
    if (!open) return;
    const made = new HandoffBodyLoader(issueKey, client, (ids) => band.eligibleLeft(ids));
    setLoader(made);
    band.use(made);
    return () => {
      made.close();
      band.use(undefined);
    };
  }, [band, client, issueKey, open]);
  const value = useMemo(() => ({ loader, watch: band.watch }), [band, loader]);
  return { band, value };
}
