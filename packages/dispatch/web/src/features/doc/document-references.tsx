import type { EditorReferences, OfferedReference, ReferenceTarget } from "@legion/proof-editor";
import { replaceEqualDeep, useQueryClient } from "@tanstack/react-query";
import {
  memo,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useNavigate } from "react-router-dom";

import { statusGlyphElement } from "../../components/list/status-glyph";
import { isPartyRoute } from "../refs/party-references";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
import { useFirstWaveMounted } from "../refs/reference-reads-together";
import {
  fetchReferenceHref,
  needsSpecSlug,
  useReferenceLabel,
  useReferenceTarget,
} from "../refs/reference-target";
import { RecordIssue } from "../refs/role-holders";
import { type DispatchReferenceRoute, parseNodeReference, referenceHref } from "../refs/routes";
import { readTextReferences, type TextSource } from "../refs/text-references";
import { useTextReferences } from "../refs/useTextReferences";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "../refs/WorkspaceLink";
import {
  drawnTarget,
  type ReferenceName,
  type ReferenceSeed,
  type ResolvedReference,
  scanReferences,
} from "./drawn-titles";
import type { EditorHandle } from "./editor";

const NO_OFFERS: readonly OfferedReference[] = [];
const NO_NAMES: Readonly<Record<string, ReferenceName>> = {};

const ReferenceTitle = memo(function ReferenceTitle({
  onName,
  reference,
  route,
}: {
  onName(reference: string, name: ReferenceName | undefined): void;
  reference: string;
  route: DispatchReferenceRoute;
}): null {
  const target = useReferenceTarget(route, { text: false });
  const { known, status } = target;
  const { text: title } = useReferenceLabel(route, target, true);
  const { text: pointer } = useReferenceLabel(route, target, false);
  useEffect(() => {
    onName(
      reference,
      title === undefined && pointer === undefined && !known
        ? undefined
        : { known, pointer, status, title }
    );
  }, [known, onName, pointer, reference, status, title]);
  useEffect(() => () => onName(reference, undefined), [onName, reference]);
  return null;
});

function sameAnswers(
  told: ReadonlyMap<string, ReferenceTarget | null>,
  next: ReadonlyMap<string, ReferenceTarget | null>
): boolean {
  if (told.size !== next.size) return false;
  for (const [words, target] of next) {
    if (!told.has(words)) return false;
    const before = told.get(words) ?? null;
    if (replaceEqualDeep(before, target) !== before) return false;
  }
  return true;
}

export const DocumentReferences = memo(function DocumentReferences({
  editor,
  seed,
  source,
}: {
  editor: EditorHandle | undefined;
  seed?: ReferenceSeed | undefined;
  source: TextSource | undefined;
}): ReactNode {
  const [offered, setOffered] = useState<readonly OfferedReference[]>(NO_OFFERS);
  const [names, setNames] = useState<Readonly<Record<string, ReferenceName>>>(NO_NAMES);
  const reports = useRef(0);
  const opened = useRef(false);
  const [drawnReport, setDrawnReport] = useState(0);
  const firstWaveMounted = useFirstWaveMounted();

  const onKeys = useCallback((keys: readonly OfferedReference[]) => {
    if (!opened.current) {
      reports.current += 1;
      setDrawnReport(reports.current);
    }
    setOffered((current) =>
      current.length === keys.length &&
      current.every(
        (one, index) => one.key === keys[index]?.key && one.mention === keys[index]?.mention
      )
        ? current
        : [...keys]
    );
  }, []);
  const reported = useRef(new Map<string, ReferenceName | undefined>());
  const handover = useRef<number | undefined>(undefined);
  const going = useRef(false);
  useEffect(() => {
    going.current = false;
    return () => {
      going.current = true;
      if (handover.current !== undefined) cancelAnimationFrame(handover.current);
      handover.current = undefined;
    };
  }, []);
  const onName = useCallback((reference: string, name: ReferenceName | undefined) => {
    if (going.current) return;
    reported.current.set(reference, name);
    if (handover.current !== undefined) return;
    handover.current = requestAnimationFrame(() => {
      handover.current = undefined;
      const reports = reported.current;
      reported.current = new Map();
      flushSync(() =>
        setNames((current) => {
          let changed: Record<string, ReferenceName> | undefined;
          for (const [key, named] of reports) {
            const now = (changed ?? current)[key];
            if (
              now?.title === named?.title &&
              now?.pointer === named?.pointer &&
              now?.status === named?.status &&
              now?.known === named?.known
            ) {
              continue;
            }
            changed ??= { ...current };
            if (named === undefined) {
              delete changed[key];
            } else {
              changed[key] = named;
            }
          }
          return changed ?? current;
        })
      );
    });
  }, []);
  const { mentioned, readable, seeded } = useMemo(() => {
    const mentions: ResolvedReference[] = [];
    const others: string[] = [];
    const answered = new Map<string, ReferenceTarget | null>();
    for (const { key, mention } of offered) {
      if (!mention) {
        const answer = seed?.answer(key);
        if (answer === undefined) others.push(key);
        else answered.set(key, answer);
        continue;
      }
      const [found] = readTextReferences(key).references;
      if (
        found?.reference !== undefined &&
        found.route !== undefined &&
        isPartyRoute(found.route)
      ) {
        mentions.push({
          address: true,
          length: undefined,
          mention: true,
          reference: found.reference,
          route: found.route,
          words: key,
        });
      }
    }
    return { mentioned: mentions, readable: others, seeded: answered };
  }, [offered, seed]);

  const { reading } = useTextReferences(readable, source);
  const resolved = useMemo(() => {
    const found: ResolvedReference[] = [...mentioned];
    for (const reference of reading.references) {
      if (reference.reference === undefined || reference.route === undefined) {
        continue;
      }
      found.push({
        address: reference.form === "address",
        length: reference.named,
        mention: false,
        reference: reference.reference,
        route: reference.route,
        words: reference.text,
      });
    }
    return found;
  }, [mentioned, reading]);

  const told = useRef<Record<"mentions" | "targets", ReadonlyMap<string, ReferenceTarget | null>>>({
    mentions: new Map(),
    targets: new Map(),
  });
  const { mentions, targets } = useMemo(() => {
    const answers = {
      mentions: new Map<string, ReferenceTarget | null>(),
      targets: new Map<string, ReferenceTarget | null>(),
    };
    for (const { key, mention } of offered) {
      (mention ? answers.mentions : answers.targets).set(key, null);
    }
    for (const [key, answer] of seeded) {
      answers.targets.set(key, answer);
    }
    for (const one of resolved) {
      const drawn = drawnTarget(one, names[one.reference]);
      if (drawn !== undefined) {
        (one.mention ? answers.mentions : answers.targets).set(one.words, drawn);
      }
    }
    told.current = {
      mentions: sameAnswers(told.current.mentions, answers.mentions)
        ? told.current.mentions
        : answers.mentions,
      targets: sameAnswers(told.current.targets, answers.targets)
        ? told.current.targets
        : answers.targets,
    };
    return told.current;
  }, [names, offered, resolved, seeded]);

  const references: EditorReferences = useMemo(
    () => ({ mentions, onKeys, scan: scanReferences, statusMark: statusGlyphElement, targets }),
    [mentions, onKeys, targets]
  );
  useLayoutEffect(() => {
    editor?.setReferences(references);
  }, [editor, references]);
  useEffect(() => {
    if (editor === undefined) return;
    return () => editor.setReferences(null);
  }, [editor]);
  useEffect(() => {
    if (editor === undefined || drawnReport !== reports.current) return;
    opened.current = true;
    firstWaveMounted?.();
  }, [drawnReport, editor, firstWaveMounted]);

  const routes = useRef(new Map<string, DispatchReferenceRoute>());
  const read = useMemo(() => {
    const distinct = new Map<string, DispatchReferenceRoute>();
    for (const { reference, route } of resolved) {
      if (distinct.has(reference)) continue;
      const kept = routes.current.get(reference);
      distinct.set(reference, kept === undefined ? route : replaceEqualDeep(kept, route));
    }
    routes.current = distinct;
    return [...distinct];
  }, [resolved]);
  return (
    <RecordIssue.Provider value={source?.issue}>
      {read.map(([reference, route]) => (
        <ReferenceTitle key={reference} onName={onName} reference={reference} route={route} />
      ))}
    </RecordIssue.Provider>
  );
});

function dispatchHrefOf(anchor: Element): string | null {
  const href = anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href");
  return href?.startsWith("dispatch://") ? href : null;
}

export function useReferenceClick(): (event: ReactMouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const workspace = useContext(AgentWorkspaceNavigation);
  return useCallback(
    (event: ReactMouseEvent<HTMLElement>) => {
      if (event.button !== 0) {
        return;
      }
      const anchor = (event.target as HTMLElement).closest<HTMLAnchorElement>("a");
      if (anchor === null || !opensInThisTab(anchor)) return;
      const picture = anchor.querySelector("img, [data-dispatch-doc-picture]") !== null;
      const target = dispatchHrefOf(anchor);
      const route = target === null ? undefined : parseNodeReference(target);
      if (!isPlainClick(event.nativeEvent)) {
        if (picture && route !== undefined && (event.ctrlKey || event.metaKey)) {
          event.preventDefault();
          if (needsSpecSlug(route)) {
            void fetchReferenceHref(queryClient, route).then((href) => {
              if (href !== undefined) window.open(href, "_blank", "noopener,noreferrer");
            });
          } else {
            const href = referenceHref(route);
            if (href !== undefined) window.open(href, "_blank", "noopener,noreferrer");
          }
        }
        return;
      }
      const selection = window.getSelection();
      if (!picture && selection !== null && !selection.isCollapsed) {
        return;
      }
      if (route === undefined) {
        if (picture) {
          event.preventDefault();
        }
        return;
      }
      event.preventDefault();
      if (needsSpecSlug(route)) {
        void fetchReferenceHref(queryClient, route).then((href) => {
          if (href !== undefined) navigate(href);
        });
        return;
      }
      const href = referenceHref(route);
      if (href === undefined) return;
      if (route.kind === "agent-session" && openStandaloneAgentPath(workspace, anchor, href))
        return;
      navigate(href);
    },
    [navigate, queryClient, workspace]
  );
}
