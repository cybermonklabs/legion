import { createContext, type ReactNode, useCallback, useContext, useMemo, useRef } from "react";
import { createPortal } from "react-dom";

import { AUTHOR_TEXT_ATTRIBUTE } from "./page-structure";

interface StageClaim {
  readonly host: HTMLElement;
}

interface StageBoard {
  element(artifactId: string): HTMLElement;
  claim(artifactId: string, host: HTMLElement): () => void;
}

function createStageBoard(): StageBoard {
  const elements = new Map<string, HTMLElement>();
  const claims = new Map<string, StageClaim[]>();
  const place = (artifactId: string): void => {
    const stage = elements.get(artifactId);
    if (stage === undefined) return;
    const best = claims.get(artifactId)?.at(-1);
    if (best === undefined) {
      stage.remove();
      return;
    }
    if (stage.parentElement !== best.host) best.host.append(stage);
  };
  return {
    claim(artifactId, host) {
      const claim: StageClaim = { host };
      claims.set(artifactId, [...(claims.get(artifactId) ?? []), claim]);
      place(artifactId);
      return () => {
        claims.set(
          artifactId,
          (claims.get(artifactId) ?? []).filter((held) => held !== claim)
        );
        place(artifactId);
      };
    },
    element(artifactId) {
      const held = elements.get(artifactId);
      if (held !== undefined) return held;
      const made = document.createElement("div");
      made.className = "flex min-w-0 flex-col";
      made.setAttribute(AUTHOR_TEXT_ATTRIBUTE, "");
      elements.set(artifactId, made);
      place(artifactId);
      return made;
    },
  };
}

const StageContext = createContext<StageBoard | undefined>(undefined);

export function DocumentStages({ children }: { children: ReactNode }): ReactNode {
  const board = useMemo(() => createStageBoard(), []);
  return <StageContext.Provider value={board}>{children}</StageContext.Provider>;
}

export function DocumentStage({
  artifactId,
  children,
}: {
  artifactId: string;
  children: ReactNode;
}): ReactNode {
  const board = useContext(StageContext);
  const stage = useMemo(() => board?.element(artifactId), [artifactId, board]);
  return stage === undefined ? children : createPortal(children, stage);
}

export function useDocumentStage(
  artifactId: string | undefined
): (node: HTMLElement | null) => void {
  const board = useContext(StageContext);
  const release = useRef<(() => void) | undefined>(undefined);
  return useCallback(
    (node: HTMLElement | null) => {
      release.current?.();
      release.current = undefined;
      if (node === null || artifactId === undefined || board === undefined) return;
      release.current = board.claim(artifactId, node);
    },
    [artifactId, board]
  );
}
