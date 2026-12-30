import type { SessionMailGap } from "@legion/contracts/envoy-native";
import { gapName } from "./mailbox-order-service";
import type { Statement } from "./mailbox-order-statements";

interface Gap {
  at: "open" | "saved" | "confirmed";
  generation: number;
}

interface GapFault {
  readonly statement: Statement;
  readonly detail: string;
}

export class MailboxGaps {
  readonly #gaps = new Map<string, Gap>();

  gives(key: string): Statement | undefined {
    const gap = this.#gaps.get(key);
    if (gap !== undefined) return gap.at === "open" ? "gapOpen" : "gap";
    this.#gaps.set(key, { at: "open", generation: 0 });
    return undefined;
  }

  saves(key: string): void {
    const gap = this.#gaps.get(key);
    if (gap !== undefined) gap.at = "saved";
  }

  page(gaps: readonly SessionMailGap[]): void {
    for (const key of gaps.map(gapName)) {
      const gap = this.#gaps.get(key);
      if (gap === undefined || gap.at === "open") continue;
      gap.at = "saved";
      gap.generation += 1;
    }
  }

  snapshot(gaps: readonly SessionMailGap[]): ReadonlyMap<string, number> {
    return new Map(
      gaps.map(gapName).map((key) => [key, this.#gaps.get(key)?.generation ?? -1] as const)
    );
  }

  confirms(sent: ReadonlyMap<string, number>): void {
    for (const [key, generation] of sent) {
      const gap = this.#gaps.get(key);
      if (gap?.generation === generation) gap.at = "confirmed";
    }
  }

  fault(gaps: readonly SessionMailGap[]): GapFault | undefined {
    const named = new Set(gaps.map(gapName));
    for (const key of named)
      if ((this.#gaps.get(key)?.at ?? "open") === "open")
        return { statement: "gap", detail: "one was not saved" };
    for (const [key, { at, generation }] of this.#gaps)
      if (at === "saved" && !named.has(key))
        return {
          statement: generation > 0 ? "gapAgain" : "gap",
          detail: "a saved one is left out",
        };
    return undefined;
  }
}
