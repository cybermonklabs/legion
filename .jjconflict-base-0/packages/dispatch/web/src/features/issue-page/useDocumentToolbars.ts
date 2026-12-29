import {
  createContext,
  createElement,
  type ReactNode,
  useCallback,
  useContext,
  useMemo,
  useRef,
  useState,
} from "react";

import type { DocumentToolbar } from "../doc/ProofDocument";

export type ToolbarSink = (artifactId: string) => (next: DocumentToolbar | undefined) => void;

export interface DocumentToolbars {
  readonly diffs: ReadonlySet<string>;
  readonly showDiff: (artifactId: string, next: boolean) => void;
  readonly toolbarSink: ToolbarSink;
  readonly toolbars: ReadonlyMap<string, DocumentToolbar>;
}

const NO_TOOLBARS: DocumentToolbars = {
  diffs: new Set(),
  showDiff: () => {},
  toolbarSink: () => () => {},
  toolbars: new Map(),
};

const DocumentToolbarsContext = createContext<DocumentToolbars>(NO_TOOLBARS);

const ToolbarSinkContext = createContext<ToolbarSink>(NO_TOOLBARS.toolbarSink);

export function DocumentToolbarsProvider({ children }: { children: ReactNode }): ReactNode {
  const held = useHeldToolbars();
  return createElement(
    ToolbarSinkContext.Provider,
    { value: held.toolbarSink },
    createElement(DocumentToolbarsContext.Provider, { value: held }, children)
  );
}

export function useDocumentToolbars(): DocumentToolbars {
  return useContext(DocumentToolbarsContext);
}

export function useToolbarSink(): ToolbarSink {
  return useContext(ToolbarSinkContext);
}

function useHeldToolbars(): DocumentToolbars {
  const [toolbars, setToolbars] = useState<ReadonlyMap<string, DocumentToolbar>>(() => new Map());
  const [diffs, setDiffs] = useState<ReadonlySet<string>>(() => new Set());
  const sinks = useRef(new Map<string, (next: DocumentToolbar | undefined) => void>());
  const showDiff = useCallback(
    (artifactId: string, next: boolean) =>
      setDiffs((held) => {
        const made = new Set(held);
        if (next) made.add(artifactId);
        else made.delete(artifactId);
        return made;
      }),
    []
  );
  const toolbarSink = useCallback(
    (artifactId: string) => {
      const held = sinks.current.get(artifactId);
      if (held !== undefined) return held;
      const made = (next: DocumentToolbar | undefined) => {
        setToolbars((held) => {
          const replaced = new Map(held);
          if (next === undefined) replaced.delete(artifactId);
          else replaced.set(artifactId, next);
          return replaced;
        });
        if (next === undefined) showDiff(artifactId, false);
      };
      sinks.current.set(artifactId, made);
      return made;
    },
    [showDiff]
  );
  return useMemo(
    () => ({ diffs, showDiff, toolbarSink, toolbars }),
    [diffs, showDiff, toolbarSink, toolbars]
  );
}
