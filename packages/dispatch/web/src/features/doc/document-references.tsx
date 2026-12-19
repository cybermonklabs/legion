import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import type { EditorReferences, OfferedReference, ReferenceTarget } from "@legion/proof-editor";
import { replaceEqualDeep, useQueryClient } from "@tanstack/react-query";
import {
  memo,
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useNavigate } from "react-router-dom";

import { useReadScopeHold } from "../../api/read-purpose";
import { statusGlyphElement } from "../../components/status-glyph";
import { issueReferenceName } from "../refs/issue-reference-name";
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
import {
  type DispatchReferenceRoute,
  issueOfRoute,
  parseNodeReference,
  referenceHref,
  shortForm,
} from "../refs/routes";
import { readTextReferences, type TextSource } from "../refs/text-references";
import { useTextReferences } from "../refs/useTextReferences";
import { AgentWorkspaceNavigation, openStandaloneAgentPath } from "../refs/WorkspaceLink";
import type { EditorHandle } from "./editor";

/**
 * What a document editor shows for the references its own text holds, and what a click on one
 * opens. The live editor and a past version both draw them, and both read them the one way the
 * dashboard reads what a text cites (`features/refs/text-references.ts`), so a bare issue key, a
 * `#id`, a bare `dispatch://` reference and a link whose text is its own address resolve under
 * exactly the rules a rendered body resolves them under. A party's mention - a link whose words
 * open with the mention sign and whose address names a party (`@legion/contracts`'s
 * `referenceReading`) - reads as that sign and the party's current name (`mentionDrawn`), as it
 * does in a rendered body (`RefLink`); a link whose text its author wrote another way keeps
 * those words.
 *
 * The editor owns the positions and this owns the grammar: the plugin hands each text block's own
 * text to `scan`, which is the one reader, and offers the distinct references it found, each a
 * key and whether a mention names it (`OfferedReference`), and this resolves them - their
 * existence, their document's question map, the whole id of a prefix, whether a mention's
 * address names a party - and hands back a title for each: a plain candidate's in `targets` and
 * a mention's in `mentions`. The document's stored text never changes (`@legion/proof-editor`'s
 * `src/reference-decorations.ts`).
 */

/** The empty answers, shared so an editor whose text cites nothing keeps one identity across
 *  renders and never hands the plugin a fresh value that says the same thing. */
const NO_OFFERS: readonly OfferedReference[] = [];
const NO_NAMES: Readonly<Record<string, ReferenceName>> = {};

/** One reference the editor's text holds, as the host resolved it. */
interface ResolvedReference {
  /** The key the editor offered it by. */
  readonly words: string;
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly length: number | undefined;
  /** Whether the editor offered it as a party's mention, which reads as the mention sign and the
   *  party's name and is answered in `EditorReferences.mentions`. */
  readonly mention: boolean;
  /** Whether its words are an address of its target, rather than a bare key or a `#id`
   *  (`TextReferenceForm`): only an address reads a post as its citation (`useReferenceLabel`). */
  readonly address: boolean;
}

/** What one reference's target answered: its current name where its words are its address
 *  (`title`), where they point at it by other words, a bare key or a `#id` (`pointer`), an
 *  issue's status, and whether Dispatch answered that it exists with no name of its own - a
 *  session it holds a record of that the registry does not name. */
interface ReferenceName {
  readonly title: string | undefined;
  readonly pointer: string | undefined;
  readonly status: string | undefined;
  readonly known: boolean;
}

/** One resolved reference's name, reported upward as its queries answer. The queries are the
 *  ones every other surface reads a reference's title through, so a title the hover card has
 *  already read costs the editor nothing, and the words are the label every link to a reference
 *  shows (`useReferenceLabel`): a post's citation where its address is written, and its title
 *  where a `#id` names it; a deleted post's deleted line, an edited post's ` · edited`. A title
 *  draws again only when its own props or reads change: a document can cite hundreds, and the
 *  host draws again at each name any of them reports. */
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
  // The editor titles a reference standing as its own words alone, which reads by the naming
  // rule (`useReferenceLabel`), by whether those words are its address.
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
  // A reference the text no longer holds takes its name with it.
  useEffect(() => () => onName(reference, undefined), [onName, reference]);
  return null;
});

/** What the editor draws over `resolved`, or undefined while it draws nothing. An issue - its
 *  own address or a tab of its page (`issueOfRoute`) - reads as its status mark and its key, as a
 *  rendered body draws it (`RefLink`), with its key, its status's words and its title as its
 *  accessible name (`issueReferenceName`), and a mention as a rendered body draws one
 *  (`@legion/contracts`'s `mentionDrawn`): the mention sign and the party's name. A target Dispatch
 *  answered exists with no title of its own - a session it holds a record of that the registry does
 *  not name - is drawn as a link in the words of its reference, as a comment draws it, and its
 *  mention as the sign and the session's short form, so its author's words never pass for a current
 *  name; every other target is drawn once its title answers, and never without one. */
function drawnTitle(
  { address, mention, reference, route }: ResolvedReference,
  name: ReferenceName | undefined
): Pick<ReferenceTarget, "label" | "status" | "title"> | undefined {
  const title = name?.title;
  if (mention) {
    const drawn = name === undefined ? undefined : mentionDrawn(name, shortForm(route));
    return drawn === undefined ? undefined : { title: drawn };
  }
  const key = issueOfRoute(route);
  if (key !== undefined) {
    const status = name?.status;
    return title === undefined || status === undefined
      ? undefined
      : { label: issueReferenceName(key, status, title), status, title: key };
  }
  const drawn = address ? title : name?.pointer;
  if (drawn !== undefined) {
    return { title: drawn };
  }
  return name?.known === true ? { title: reference } : undefined;
}

/** Whether `next` tells the editor to draw what `told` did: the same candidates, each with the
 *  same title or none (`replaceEqualDeep` gives back its first value where the second holds the
 *  same values). */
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

/**
 * Feeds `editor` the references its text holds and their titles, and renders nothing of its own.
 * `source` is the record the text is - the document itself - whose question map the server
 * answers for, so a `#id` in the editor resolves exactly as it does in a rendered body
 * (`useTextReferences`). Text of no record resolves no `#id`.
 *
 * The reads of the references an editor's text holds as it opens are what the page that mounted
 * it reads, however long the editor takes to open, so the scope open at this mount stays open
 * (`useReadScopeHold`) until the editor has opened: until it has read its whole text and the
 * first reads of what it found have subscribed, or it found nothing. Those reads keep the scope
 * open while they are out, as any read does, so what each answer leads to - a question map's
 * ask, a short id's whole one - is read in it too; what the editor offers after that is read as
 * any later mount is. `opening` says whether the host is opening the editor for what the page
 * shows now; false lets the scope go before the editor has opened: once the host's load has
 * failed, its admission was refused or its socket is down, and while it shows something else in
 * the editor's place.
 */
export const DocumentReferences = memo(function DocumentReferences({
  editor,
  opening,
  source,
}: {
  editor: EditorHandle | undefined;
  opening: boolean;
  source: TextSource | undefined;
}): ReactNode {
  // The references the editor last offered: every candidate its reader found in the document,
  // which is what this resolves - never the markdown the page loaded, which a typed reference is
  // not in. `offering` is what it offered last, which `offered` holds from the next render on.
  const offering = useRef<readonly OfferedReference[]>(NO_OFFERS);
  const [offered, setOffered] = useState<readonly OfferedReference[]>(NO_OFFERS);
  const [names, setNames] = useState<Readonly<Record<string, ReferenceName>>>(NO_NAMES);
  // The editor that has opened (the effect below sets it), which holds no scope from then on.
  const [opened, setOpened] = useState<EditorHandle | undefined>(undefined);
  useReadScopeHold(opening && (editor === undefined || opened !== editor));
  // How many times the editor has reported its candidates, and the report the rendered titles
  // were drawn from: the page's reads are let go once the titles of the editor's last report have
  // mounted (below). They are counted only until then (`wavesLetGo`): letting the reads go a
  // second time does nothing, so a later report that names the same candidates renders nothing.
  const reports = useRef(0);
  const wavesLetGo = useRef(false);
  const [drawnReport, setDrawnReport] = useState(0);
  const firstWaveMounted = useFirstWaveMounted();

  const onKeys = useCallback((keys: readonly OfferedReference[]) => {
    if (!wavesLetGo.current) {
      reports.current += 1;
      setDrawnReport(reports.current);
    }
    const current = offering.current;
    if (
      current.length === keys.length &&
      current.every(
        (one, index) => one.key === keys[index]?.key && one.mention === keys[index]?.mention
      )
    ) {
      return;
    }
    offering.current = [...keys];
    setOffered(offering.current);
  }, []);
  // The names reported since the last frame, handed to the editor together at the next one: the
  // titles of a document's references answer one read at a time, and each handover redraws the
  // titles over the whole document. The handover commits inside the frame's callback
  // (`flushSync`), so the editor draws the titles before that frame is painted: a tab hidden while
  // its names answered, where no frame runs, shows them in its first frame back.
  const reported = useRef(new Map<string, ReferenceName | undefined>());
  const handover = useRef<number | undefined>(undefined);
  // Whether this host is unmounting: React runs its cleanup before its titles', and each title's
  // cleanup reports its name gone, which must ask for no frame once the host is going.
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
  // Every candidate the one reader finds, resolved or not: what a candidate resolves to is the
  // host's answer below, so facts the editor never sees cannot change where a candidate is.
  const scan = useCallback(
    (text: string) =>
      readTextReferences(text).references.map((reference) => ({
        end: reference.end,
        key: reference.text,
        start: reference.start,
      })),
    []
  );

  // A mention's key is its link's whole address, which needs no fact to read and is a mention
  // only where it names a party; every other key is read by the one reader with its facts.
  const { mentioned, readable } = useMemo(() => {
    const mentions: ResolvedReference[] = [];
    const others: string[] = [];
    for (const { key, mention } of offered) {
      if (!mention) {
        others.push(key);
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
    return { mentioned: mentions, readable: others };
  }, [offered]);

  // Each candidate is read as the whole mention it was, on its own: the editor's words never
  // become one text, so nothing another word holds can end this one (`readTextCandidates`).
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

  // What the editor is told to draw, kept as it was last told while it draws the same: each read
  // that answers - a key found to name an issue, a question map - makes the answers anew, and the
  // editor draws the titles over the whole document again for each new value it is handed.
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
    for (const one of resolved) {
      const drawn = drawnTitle(one, names[one.reference]);
      if (drawn === undefined) {
        continue;
      }
      const { length, reference, route } = one;
      (one.mention ? answers.mentions : answers.targets).set(one.words, {
        ...drawn,
        // A person opens no page, so their name is drawn as words and no link (R5).
        href: route.kind === "person" ? undefined : reference,
        length,
      });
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
  }, [names, offered, resolved]);

  const references: EditorReferences = useMemo(
    () => ({ mentions, onKeys, scan, statusMark: statusGlyphElement, targets }),
    [mentions, onKeys, scan, targets]
  );
  // The editor draws its references from these while it is this one: an answer replaces them in
  // place, and the editor keeps the candidates it read for the same `scan` and reads no text
  // again (`setReferences`). Only its own teardown, or another editor, takes them off.
  useEffect(() => {
    if (editor === undefined) return;
    return () => editor.setReferences(null);
  }, [editor]);
  useEffect(() => {
    editor?.setReferences(references);
  }, [editor, references]);
  // The editor has opened once what its first reading found is drawn here. The first
  // `setReferences` an editor is handed reads its whole text and offers what it found before it
  // returns, or offers nothing for a text that cites nothing, so the commit that renders that
  // offer - this one, where it offered nothing new - has subscribed the first read of each
  // reference in it: this component's own, in the hooks above, and each title's, whose effects
  // run before their parent's.
  useEffect(() => {
    if (editor !== undefined && opened !== editor && offered === offering.current) {
      setOpened(editor);
    }
  }, [editor, offered, opened]);

  // On a page that gathers its reads (`ReadTogether`), its reads go once the editor has built and
  // the titles of every candidate it reported have mounted, so the link titles, the reads of the
  // ask blocks drawn while it built and the key and question-map reads of its text go in one
  // flush (`ReadTogether`). The editor reports its candidates as it is handed the
  // references (the effect above), and a report renders the titles it names in the next commit,
  // whose children subscribe before this effect runs; a document with no candidate reports none,
  // and its reads go at once. The titles a `#id` or a shortened id resolves to mount once the map
  // or the graph read answers, which `useTextReferences` and `useWholeRouteRead` hold the page's
  // last request for, so they join it.
  useEffect(() => {
    if (editor === undefined || drawnReport !== reports.current) return;
    wavesLetGo.current = true;
    firstWaveMounted?.();
  }, [drawnReport, editor, firstWaveMounted]);

  // One mount per reference, since a title is a query of its own, read through the page's reads
  // where the page gathers them; a reference two candidates write differently is read once. Each
  // reading of the text answers its routes in objects of its own, so a reference keeps the route
  // object it was last read with while the new one holds the same values (`replaceEqualDeep`): a
  // reading that changes no reference draws no title again.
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
  // Each title reads its role by the issue the document is on, as a rendered body of the same
  // text does (`RecordIssue`).
  return (
    <RecordIssue.Provider value={source?.issue}>
      {read.map(([reference, route]) => (
        <ReferenceTitle key={reference} onName={onName} reference={reference} route={route} />
      ))}
    </RecordIssue.Provider>
  );
});

/** A rendered link mark's `dispatch://` target, if any. `@legion/proof-editor`'s Markdown
 * serializer sanitizes a `dispatch://` href to `""` (Milkdown's link sanitizer only allows
 * http/https/mailto/tel/ftp — a document strangers can edit should never render an
 * attacker-chosen non-http scheme as a clickable href) and tags the anchor with
 * `data-dispatch-href` carrying the original target instead; a title the editor draws over a
 * reference carries the same attribute. */
function dispatchHrefOf(anchor: Element): string | null {
  const href = anchor.getAttribute("data-dispatch-href") ?? anchor.getAttribute("href");
  return href?.startsWith("dispatch://") ? href : null;
}

/**
 * What a click inside a document's container does with a `dispatch://` link: the editor's own
 * link marks and the titles it draws over the references in its text both carry their target in
 * `data-dispatch-href`, and both open it in the dashboard. A past version's container takes the
 * same handler as the live editor's, so a reference in a version a reader is reading opens what
 * it names.
 */
export function useReferenceClick(): (event: ReactMouseEvent<HTMLElement>) => void {
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const workspace = useContext(AgentWorkspaceNavigation);
  return useCallback(
    (event: ReactMouseEvent<HTMLElement>) => {
      // Leave modified clicks and clicks that end a text selection to the browser or editor.
      if (!isPlainClick(event.nativeEvent)) return;
      const selection = window.getSelection();
      if (selection !== null && !selection.isCollapsed) {
        return;
      }
      const anchor = (event.target as HTMLElement).closest<HTMLAnchorElement>("a");
      if (anchor === null || !opensInThisTab(anchor)) return;
      // The link's target is a node its author named, and opening it is a read, so it is read
      // as a node's reference, whatever the length of its name.
      const target = dispatchHrefOf(anchor);
      const route = target === null ? undefined : parseNodeReference(target);
      if (route === undefined) {
        return;
      }
      event.preventDefault();
      // A block of a spec pinned to a version opens that version under the spec's slug, which
      // only the issue names; every other reference's href is known at once. A reference that
      // opens no page of this dashboard - a person, whom nothing shows (R5) - goes nowhere:
      // the click is taken all the same and stops here, rather than navigating to the empty
      // path, which React Router reads as this page without the version and the block the
      // reader is on.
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
