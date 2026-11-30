import { createContext, type ReactNode, useCallback, useContext, useMemo, useState } from "react";

/**
 * What the reader's acts on the outline drew that the view's first load did not read
 * (dispatch://INFRA-6679's act table): the names of the rows an unfold draws, and the whole
 * results of a check whose result rows it draws, whose words the first load's results
 * (`results=standing`) leave out. The outline says what each act drew (`IssueTree.tsx`), and
 * every reader of the issue's tree reads them (`useIssueTree.ts`), so the outline, the view row,
 * the foot and Details build one tree from one request of each. Each act's names are a read of
 * their own, of the addresses its rows need that no read the page made before holds, so an
 * unfold reads the names of its new rows alone and never the first draw's again. Held for one
 * issue's page: the page's providers draw it keyed by the issue (`slots/providers.tsx`).
 */
export interface ActReads {
  /** The block id of each check whose result rows an act drew, each once, in the order the acts
   *  drew them: each is read whole (`issueCheckResultsQuery`). */
  readonly checks: readonly string[];
  /** Says an act drew rows that need the names of `names` and the whole results of `checks`;
   *  what an earlier act asked for already is no new read, and an act that asks for nothing
   *  new changes nothing. */
  readonly drew: (drawn: {
    readonly checks: readonly string[];
    readonly names: readonly string[];
  }) => void;
  /** The names each act asked for, one set of addresses for each act that needed one, in the
   *  order the acts drew them, no address in two. */
  readonly names: readonly (readonly string[])[];
}

/** No act drew anything: what a tree reads outside the page's providers, where no act is said. */
const NO_ACT_READS: ActReads = { checks: [], drew: () => {}, names: [] };

const ActReadsContext = createContext<ActReads>(NO_ACT_READS);

/** What the reader's acts drew on this page (`ActReads`). */
export function useActReads(): ActReads {
  return useContext(ActReadsContext);
}

/** Holds what the reader's acts drew for one issue's page (`ActReads`). */
export function ActReadsProvider({ children }: { readonly children: ReactNode }): ReactNode {
  const [held, setHeld] = useState<Pick<ActReads, "checks" | "names">>({ checks: [], names: [] });
  const drew = useCallback<ActReads["drew"]>((drawn) => {
    setHeld((was) => {
      const checks = [...new Set(drawn.checks)].filter((check) => !was.checks.includes(check));
      const asked = new Set(was.names.flat());
      const names = [...new Set(drawn.names)].filter((reference) => !asked.has(reference)).sort();
      if (checks.length === 0 && names.length === 0) return was;
      return {
        checks: checks.length === 0 ? was.checks : [...was.checks, ...checks],
        names: names.length === 0 ? was.names : [...was.names, names],
      };
    });
  }, []);
  const value = useMemo<ActReads>(() => ({ ...held, drew }), [drew, held]);
  return <ActReadsContext.Provider value={value}>{children}</ActReadsContext.Provider>;
}
