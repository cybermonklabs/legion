import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import type { EditorReferences, OfferedReference, ReferenceTarget } from "@legion/proof-editor";
import { useQueryClient } from "@tanstack/react-query";
import {
  type MouseEvent as ReactMouseEvent,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
} from "react";
import { useNavigate } from "react-router-dom";

import { statusGlyphElement } from "../../components/status-glyph";
import { issueReferenceName } from "../refs/issue-reference-name";
import { isPartyRoute } from "../refs/party-references";
import { isPlainClick, opensInThisTab } from "../refs/picture-lightbox";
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
import { useTextReferencesRead } from "../refs/useTextReferences";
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
 *  where a `#id` names it; a deleted post's deleted line, an edited post's ` · edited`. */
function ReferenceTitle({
  onName,
  onSettled,
  reference,
  route,
}: {
  onName(reference: string, name: ReferenceName | undefined): void;
  onSettled?: (reference: string, settled: boolean) => void;
  reference: string;
  route: DispatchReferenceRoute;
}): null {
  const target = useReferenceTarget(route, { text: false });
  const { known, settled, status } = target;
  // The editor titles a reference standing as its own words alone, which reads by the naming
  // rule (`useReferenceLabel`), by whether those words are its address.
  const titleLabel = useReferenceLabel(route, target, true);
  const pointerLabel = useReferenceLabel(route, target, false);
  const title = titleLabel.text;
  const pointer = pointerLabel.text;
  const nameSettled = settled && titleLabel.settled && pointerLabel.settled;
  useEffect(() => {
    onName(
      reference,
      title === undefined && pointer === undefined && !known
        ? undefined
        : { known, pointer, status, title }
    );
  }, [known, onName, pointer, reference, status, title]);
  useEffect(() => {
    onSettled?.(reference, nameSettled);
    return () => onSettled?.(reference, false);
  }, [nameSettled, onSettled, reference]);
  // A reference the text no longer holds takes its name with it.
  useEffect(() => () => onName(reference, undefined), [onName, reference]);
  return null;
}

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

/**
 * Feeds `editor` the references its text holds and their titles, and renders nothing of its own.
 * `source` is the record the text is - the document itself - whose question map the server
 * answers for, so a `#id` in the editor resolves exactly as it does in a rendered body
 * (`useTextReferences`). Text of no record resolves no `#id`.
 * `onReady` reports only after this editor's first synchronous candidate scan and after the
 * resolved titles have been handed back to it. Later reference updates remain live.
 */
export function DocumentReferences({
  editor,
  onReady,
  source,
}: {
  editor: EditorHandle | undefined;
  onReady?: (editor: EditorHandle) => void;
  source: TextSource | undefined;
}): ReactNode {
  // The references the editor last offered: every candidate its reader found in the document,
  // which is what this resolves - never the markdown the page loaded, which a typed reference is
  // not in.
  const [offers, setOffers] = useState<
    { editor: EditorHandle | undefined; keys: readonly OfferedReference[] } | undefined
  >(undefined);
  const offered =
    offers !== undefined && (onReady === undefined || offers.editor === editor)
      ? offers.keys
      : NO_OFFERS;
  const [names, setNames] = useState<Readonly<Record<string, ReferenceName>>>(NO_NAMES);
  const [titles, setTitles] = useState<
    { editor: EditorHandle | undefined; references: ReadonlySet<string> } | undefined
  >(undefined);
  const [scanned, setScanned] = useState<EditorHandle>();
  const offerOwner = onReady === undefined ? undefined : editor;

  const onKeys = useCallback(
    (keys: readonly OfferedReference[]) => {
      setOffers((current) =>
        current !== undefined &&
        current.editor === offerOwner &&
        current.keys.length === keys.length &&
        current.keys.every(
          (one, index) => one.key === keys[index]?.key && one.mention === keys[index]?.mention
        )
          ? current
          : { editor: offerOwner, keys: [...keys] }
      );
    },
    [offerOwner]
  );
  const onName = useCallback((reference: string, name: ReferenceName | undefined) => {
    setNames((current) => {
      const now = current[reference];
      if (
        now?.title === name?.title &&
        now?.pointer === name?.pointer &&
        now?.status === name?.status &&
        now?.known === name?.known
      ) {
        return current;
      }
      const next = { ...current };
      if (name === undefined) {
        delete next[reference];
      } else {
        next[reference] = name;
      }
      return next;
    });
  }, []);
  const onTitleSettled = useCallback(
    (reference: string, settled: boolean) => {
      setTitles((current) => {
        const previous =
          current !== undefined && current.editor === editor ? current.references : undefined;
        if ((previous?.has(reference) ?? false) === settled) return current;
        const next = new Set(previous);
        if (settled) {
          next.add(reference);
        } else {
          next.delete(reference);
        }
        return { editor, references: next };
      });
    },
    [editor]
  );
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
  const {
    references: { reading },
    settled,
  } = useTextReferencesRead(readable, source);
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
    return answers;
  }, [names, offered, resolved]);

  const references: EditorReferences = useMemo(
    () => ({ mentions, onKeys, scan, statusMark: statusGlyphElement, targets }),
    [mentions, onKeys, scan, targets]
  );
  useEffect(() => {
    if (editor === undefined) return;
    editor.setReferences(references);
    // setReferences scans the current document synchronously. The plugin reports changed keys
    // before returning, but reports nothing for an empty scan, whose keys keep their identity.
    // Wait for the next render to use that report, never the initial empty NO_OFFERS.
    if (onReady !== undefined) setScanned(editor);
    return () => editor.setReferences(null);
  }, [editor, onReady, references]);

  useEffect(() => {
    if (
      editor !== undefined &&
      scanned === editor &&
      settled &&
      resolved.every(
        (one) =>
          titles !== undefined && titles.editor === editor && titles.references.has(one.reference)
      )
    ) {
      onReady?.(editor);
    }
  }, [editor, onReady, resolved, scanned, settled, titles]);

  // One mount per reference, since a title is a query of its own; a reference two candidates
  // write differently is read once.
  const read = useMemo(() => {
    const distinct = new Map<string, DispatchReferenceRoute>();
    for (const { reference, route } of resolved) {
      if (!distinct.has(reference)) {
        distinct.set(reference, route);
      }
    }
    return [...distinct];
  }, [resolved]);
  // Each title reads its role by the issue the document is on, as a rendered body of the same
  // text does (`RecordIssue`).
  return (
    <RecordIssue.Provider value={source?.issue}>
      {read.map(([reference, route]) => (
        <ReferenceTitle
          key={reference}
          onName={onName}
          onSettled={onReady === undefined ? undefined : onTitleSettled}
          reference={reference}
          route={route}
        />
      ))}
    </RecordIssue.Provider>
  );
}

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
