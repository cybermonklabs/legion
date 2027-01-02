import { Component, type ReactNode, type RefObject } from "react";
import { moveTheBox, putTheBoxAt, whatScrolls, whereTheReaderIs } from "../../lib/readers-place";
import { ROW_ATTRIBUTE } from "../conversation-tree/row-name";
import { BLOCK_ID_ATTRIBUTE } from "../doc/block-id";
import { refocusWhenSettled } from "../doc/refocus-when-settled";

const LINE_NAMES = [BLOCK_ID_ATTRIBUTE, ROW_ATTRIBUTE];

interface PlaceAfterBackProps {
  readonly main: RefObject<HTMLElement | null>;
  readonly pathname: string;
}

interface Line {
  readonly selector: string;
  readonly top: number;
}

interface Place {
  readonly height: number;
  readonly line: Line | undefined;
  readonly top: number;
}

interface Landing {
  at: number;
  reached: boolean;
  readonly place: Place;
  readonly stop: () => void;
}

let cameBackTo: string | undefined;

export function entryNow(): string | undefined {
  const state: unknown = window.history.state;
  if (typeof state !== "object" || state === null || !("idx" in state) || state.idx === undefined)
    return undefined;
  return `${state.idx} ${"key" in state ? state.key : undefined}`;
}

export function theReaderCameBack(): boolean {
  return cameBackTo !== undefined && cameBackTo === entryNow();
}

function drawnLine({ selector }: Line): HTMLElement | undefined {
  return [...document.querySelectorAll<HTMLElement>(selector)].find(
    (line) => line.getClientRects().length > 0 && whatScrolls(line) === null
  );
}

function lineAtTheTop(): Line | undefined {
  let found: Line | undefined;
  for (const name of LINE_NAMES) {
    for (const line of document.querySelectorAll<HTMLElement>(`[${name}]`)) {
      const { bottom, height, top } = line.getBoundingClientRect();
      if (height === 0 || bottom <= 0 || top >= window.innerHeight) continue;
      if (found !== undefined && Math.abs(found.top) <= Math.abs(top)) continue;
      if (whatScrolls(line) !== null) continue;
      found = { selector: `[${name}="${CSS.escape(line.getAttribute(name) ?? "")}"]`, top };
    }
  }
  return found;
}

export class PlaceAfterBack extends Component<PlaceAfterBackProps> {
  private readonly left = new Map<string, Place>();
  private entry = entryNow();
  private landing: Landing | undefined;

  getSnapshotBeforeUpdate({ pathname }: Readonly<PlaceAfterBackProps>): Place | null {
    const from = this.entry;
    const entry = entryNow();
    if (entry === from) return null;
    if (from !== undefined) this.left.set(from, this.placeToLeave());
    this.stop();
    this.entry = entry;
    cameBackTo = undefined;
    if (entry === undefined || pathname === this.props.pathname) return null;
    const place = this.left.get(entry);
    if (place === undefined) return null;
    cameBackTo = entry;
    return place;
  }

  componentDidUpdate(_before: unknown, _state: unknown, place: Place | null): void {
    const main = this.props.main.current;
    if (place !== null && main !== null) this.land(place, main);
  }

  componentWillUnmount(): void {
    this.stop();
    cameBackTo = undefined;
  }

  private placeToLeave(): Place {
    const top = whereTheReaderIs(null);
    const landing = this.landing;
    if (landing !== undefined && !landing.reached && landing.at === top) return landing.place;
    return {
      height: document.documentElement.scrollHeight,
      line: lineAtTheTop(),
      top,
    };
  }

  private land(place: Place, main: HTMLElement): void {
    const putBack = (theReaderActed: boolean): void => {
      if (theReaderActed && landing.reached) return;
      const { line } = place;
      const drawn = line === undefined ? undefined : drawnLine(line);
      if (line !== undefined && drawn !== undefined) {
        moveTheBox(null, drawn.getBoundingClientRect().top - line.top);
        landing.reached = true;
      } else if (!landing.reached) {
        putTheBoxAt(null, place.top);
        landing.reached = document.documentElement.scrollHeight >= place.height;
      }
      landing.at = whereTheReaderIs(null);
    };
    const landing: Landing = {
      at: 0,
      place,
      reached: false,
      stop: refocusWhenSettled(putBack, main),
    };
    this.landing = landing;
    putBack(false);
  }

  private stop(): void {
    this.landing?.stop();
    this.landing = undefined;
  }

  render(): ReactNode {
    return null;
  }
}
