import type { ArtifactWithTrees } from "@legion/contracts";
import type { FolderV2 } from "@legion/contracts/dispatch-api-v2";
import { Button, Checkbox, DisclosureButton, DragHandle, Field, Input } from "@legion/design/ui";
import {
  createContext,
  type DragEvent,
  type KeyboardEvent,
  type ReactNode,
  useContext,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import type { BarActionRefusal, MoreRowProps } from "../../components/BarAction";
import { MoreMenu } from "../../components/MoreMenu";
import { SelectionBar } from "../../components/SelectionBar";
import { ListMoreControl } from "../../components/ShowMore";
import { StepButton } from "../../components/StepButton";
import { TruncatedText } from "../../components/TruncatedText";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { MD_VIEWPORT_QUERY, useMediaQuery } from "../../hooks/useDialog";
import { calloutInfoBg, calloutInfoBorder } from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  textMutedOnSurface,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { useListPages } from "../issue-page/details-leaves";
import { AppDialog, AppDialogActions, AppDialogTitle } from "../shell/AppDialog";
import { type Folds, takeShownDocument, useFolds } from "./fold-store";
import {
  buildFolderTree,
  carriesDocuments,
  counted,
  DOCUMENTS_DRAG_TYPE,
  type FolderNode,
  folderChain,
  folderPath,
  type ItemKind,
  isWithin,
  type MoveTarget,
  matchingRows,
  movedFoldersOf,
  moveTargets,
  plannedMove,
  rowsOf,
  type Selection,
  selectionNow,
  type FolderTree as Tree,
  type TreeLevel,
  type TreeRow,
} from "./folder-tree";
import {
  dragWords,
  FOLDER_WORDS,
  inPath,
  itemWords,
  moveTitle,
  pathWords,
  selectWords,
} from "./folder-words";
import { useDeleteFolder, useMoveItems, useRenameFolder } from "./folder-writes";
import { TitleForm } from "./TitleForm";

const NOTHING: Selection = new Map();

const GRIP_QUERY = `(pointer: fine) and ${MD_VIEWPORT_QUERY}`;

export const ROW_ATTRIBUTE = "data-tree-row";

const ROW_MENU = "data-row-menu";

export interface DocumentRowParts {
  readonly firstScreen: boolean;
  readonly lead: ReactNode;
  readonly move: MoreRowProps;
  readonly place: string | undefined;
}

type DocumentRow = (artifact: ArtifactWithTrees, parts: DocumentRowParts) => ReactNode;

interface FocusAfter {
  readonly id: string;
  readonly on: "checkbox" | "link";
}

interface Chooser {
  readonly fromSelection: boolean;
  readonly items: Selection;
}

interface TreeActs {
  readonly dragging: Selection | null;
  readonly dropAt: string | null | undefined;
  readonly folds: Folds;
  readonly grips: boolean;
  readonly issueKey: string;
  readonly onDelete: (node: FolderNode<ArtifactWithTrees>) => void;
  readonly openChooser: (items: Selection) => void;
  readonly refusal: BarActionRefusal | undefined;
  readonly row: DocumentRow;
  readonly select: (id: string, kind: ItemKind) => void;
  readonly selection: Selection;
  readonly setDropAt: (target: string | null | undefined) => void;
  readonly startDrag: (event: DragEvent<HTMLElement>, id: string, kind: ItemKind) => void;
  readonly stopDrag: () => void;
  readonly drop: (event: DragEvent<HTMLElement>, destination: string | null) => void;
}

const Acts = createContext<TreeActs | null>(null);

function useActs(): TreeActs {
  const acts = useContext(Acts);
  if (acts === null) throw new Error("A folder row needs its tree.");
  return acts;
}

function dropProps(acts: TreeActs, destination: string | null, takes: boolean) {
  return {
    onDragLeave: () => {
      if (acts.dropAt === destination) acts.setDropAt(undefined);
    },
    onDragOver: (event: DragEvent<HTMLElement>) => {
      if (!carriesDocuments(event) || !takes) return;
      event.preventDefault();
      event.stopPropagation();
      event.dataTransfer.dropEffect = "move";
      if (acts.dropAt !== destination) acts.setDropAt(destination);
    },
    onDrop: (event: DragEvent<HTMLElement>) => {
      if (!carriesDocuments(event) || !takes) return;
      acts.drop(event, destination);
    },
  };
}

function RowLead({ id, kind, name }: { id: string; kind: ItemKind; name: string }): ReactNode {
  const acts = useActs();
  return (
    <span className="flex shrink-0 items-center gap-1">
      <Checkbox
        checked={acts.selection.has(id)}
        label={selectWords(name)}
        labelHidden
        onCheckedChange={() => acts.select(id, kind)}
        pressSquare
      />
      {acts.grips ? (
        <DragHandle
          label={dragWords(name)}
          onDragEnd={acts.stopDrag}
          onDragStart={(event) => acts.startDrag(event, id, kind)}
          tabIndex={-1}
        />
      ) : null}
    </span>
  );
}

export function RowMenu({ actions }: { readonly actions: readonly MoreRowProps[] }): ReactNode {
  return (
    <span className="flex shrink-0" {...{ [ROW_MENU]: "" }}>
      <MoreMenu actions={actions} name={FOLDER_WORDS.more} size="compact" />
    </span>
  );
}

function rowMenuOf(target: EventTarget): HTMLElement | null {
  if (!(target instanceof Element) || target.matches("input, textarea")) return null;
  const row = target.closest(`[${ROW_ATTRIBUTE}]`);
  const trigger = row?.querySelector<HTMLElement>(`[${ROW_MENU}] [aria-haspopup="menu"]`);
  if (row === null || trigger == null) return null;
  return trigger.closest(`[${ROW_ATTRIBUTE}]`) === row ? trigger : null;
}

function moveAction(acts: TreeActs, id: string, kind: ItemKind): MoreRowProps {
  return {
    label: FOLDER_WORDS.move,
    onPress: () => acts.openChooser(new Map([[id, kind]])),
    opens: "dialog",
    refusal: acts.refusal,
  };
}

function FolderRow({
  first,
  flat,
  node,
}: {
  first: boolean;
  flat: boolean;
  node: FolderNode<ArtifactWithTrees>;
}): ReactNode {
  const acts = useActs();
  const { folder } = node;
  const open = !flat && acts.folds.open.has(node.id);
  const rename = useRenameFolder(acts.issueKey, folder);
  const remove = useDeleteFolder(acts.issueKey, () => acts.onDelete(node));
  const takes = acts.dragging !== null && !isWithin(node, movedFoldersOf(acts.dragging));
  const problem = rename.draft === undefined ? remove.problem : undefined;
  const name = (
    <TruncatedText
      className="min-w-0 font-medium"
      elementTiming={first ? "issue-panel-content" : undefined}
      title={folder.name}
    >
      {folder.name}
    </TruncatedText>
  );
  return (
    <li
      className={`border-b last:border-b-0 ${borderDefault}`}
      data-testid={`folder-${folder.id}`}
      {...{ [ROW_ATTRIBUTE]: folder.id }}
    >
      <div
        className={`flex flex-wrap items-center gap-x-3 gap-y-2 rounded-md py-2 ${
          acts.dropAt === folder.id && takes ? "outline-2 outline-focus outline-dashed" : ""
        }`}
        data-folder-target={takes ? "" : undefined}
        {...dropProps(acts, folder.id, takes)}
      >
        <div className="flex min-w-0 flex-1 items-center gap-2">
          <RowLead id={folder.id} kind="folder" name={folder.name} />
          {flat ? (
            <span className="flex min-w-0 flex-col">
              {name}
              <span className={`text-xs ${textMutedOnSurface}`}>
                {inPath(folderPath(node.parent))}
              </span>
            </span>
          ) : (
            <DisclosureButton
              data-folder-fold={folder.id}
              onClick={() => acts.folds.toggle(folder.id)}
              open={open}
            >
              {name}
              <span className={`whitespace-nowrap text-xs ${textMutedOnSurface}`}>
                {itemWords({ documents: node.documents.length, folders: node.folders.length })}
              </span>
            </DisclosureButton>
          )}
        </div>
        <TitleForm
          busyLabel={FOLDER_WORDS.saving}
          cancelOnEscape
          fieldLabel={FOLDER_WORDS.folderName}
          formLabel={`${FOLDER_WORDS.rename} ${folder.name}`}
          onCancel={rename.close}
          onSubmit={(event) => {
            event.preventDefault();
            rename.submit();
          }}
          onTitleChange={rename.setDraft}
          open={rename.draft !== undefined}
          pending={rename.pending}
          problem={rename.problem}
          refusal={acts.refusal?.words ?? null}
          refusalShownBy={acts.refusal?.id}
          submitLabel={FOLDER_WORDS.save}
          title={rename.draft ?? folder.name}
        >
          <RowMenu
            actions={[
              { label: FOLDER_WORDS.rename, onPress: rename.open, refusal: acts.refusal },
              moveAction(acts, folder.id, "folder"),
              {
                label: remove.pending ? FOLDER_WORDS.deleting : FOLDER_WORDS.delete,
                onPress: () => remove.remove(folder),
                pending: remove.pending,
                refusal: acts.refusal,
              },
            ]}
          />
        </TitleForm>
        {problem === undefined ? null : (
          <p className={`w-full text-sm ${dangerText}`} role="alert">
            {problem}
          </p>
        )}
      </div>
      {open ? <Level level={node} nested /> : null}
    </li>
  );
}

function Row({
  first,
  flat,
  row,
  tree,
}: {
  first: boolean;
  flat: boolean;
  row: TreeRow<ArtifactWithTrees>;
  tree: Tree<ArtifactWithTrees>;
}): ReactNode {
  const acts = useActs();
  if (row.kind === "folder") return <FolderRow first={first} flat={flat} node={row.node} />;
  const { document } = row;
  return acts.row(document, {
    firstScreen: first,
    lead: <RowLead id={document.id} kind="document" name={document.name} />,
    move: moveAction(acts, document.id, "document"),
    place: flat ? inPath(folderPath(tree.folderOf(document.id))) : undefined,
  });
}

function Rows({
  flat,
  nested,
  rows,
  tree,
}: {
  flat: boolean;
  nested: boolean;
  rows: readonly TreeRow<ArtifactWithTrees>[];
  tree: Tree<ArtifactWithTrees>;
}): ReactNode {
  const pages = useListPages<HTMLUListElement>();
  return (
    <>
      <ul
        className={
          nested
            ? `mb-2 ml-2 min-w-0 border-l pl-2 md:ml-3 md:pl-3 ${borderDefault}`
            : `rounded-lg border px-3 ${borderDefault}`
        }
        ref={pages.list}
      >
        {rows.slice(0, pages.drawn).map((row, index) => (
          <Row first={!nested && index === 0} flat={flat} key={row.id} row={row} tree={tree} />
        ))}
      </ul>
      <ListMoreControl className={nested ? "pl-4" : ""} more={pages.more(rows.length)} />
    </>
  );
}

const TreeOf = createContext<Tree<ArtifactWithTrees> | null>(null);

function Level({
  level,
  nested,
}: {
  level: TreeLevel<ArtifactWithTrees>;
  nested: boolean;
}): ReactNode {
  const tree = useContext(TreeOf);
  const rows = rowsOf(level);
  if (tree === null) return null;
  if (rows.length === 0) {
    return <p className={`mb-2 ml-4 py-2 text-sm ${textMutedOnSurface}`}>{FOLDER_WORDS.empty}</p>;
  }
  return <Rows flat={false} nested={nested} rows={rows} tree={tree} />;
}

function MoveChooser({
  items,
  onClose,
  onMove,
  pending,
  problem,
  targets,
}: {
  items: Selection;
  onClose: () => void;
  onMove: (destination: string | null) => void;
  pending: boolean;
  problem: string | undefined;
  targets: readonly MoveTarget[];
}): ReactNode {
  const [query, setQuery] = useState("");
  const [picked, setPicked] = useState<string | undefined>(undefined);
  const search = useRef<HTMLInputElement>(null);
  const group = useId();
  const words = query.trim().toLocaleLowerCase();
  const shown = targets.filter(({ path }) => pathWords(path).toLocaleLowerCase().includes(words));
  const gone = picked !== undefined && !targets.some(({ id }) => (id ?? "") === picked);
  const title = moveTitle(counted(items));
  return (
    <AppDialog
      backdrop={50}
      className="space-y-3"
      initialFocusRef={search}
      label={title}
      onClose={() => {
        if (!pending) onClose();
      }}
      placement="top"
      width="lg"
    >
      <AppDialogTitle>{title}</AppDialogTitle>
      <Field label={FOLDER_WORDS.chooserSearch}>
        <Input onChange={(event) => setQuery(event.target.value)} ref={search} value={query} />
      </Field>
      {shown.length === 0 ? (
        <p className={`text-sm ${textMutedOnSurface}`}>{FOLDER_WORDS.noFolder}</p>
      ) : (
        <fieldset className="max-h-72 min-w-0 overflow-y-auto [overflow-wrap:anywhere]">
          <legend className="sr-only">{FOLDER_WORDS.where}</legend>
          {shown.map(({ id, path }) => (
            <label
              className={`flex min-h-11 cursor-pointer items-center gap-2 rounded-md px-2 text-sm hover:bg-surface-hover ${textSecondaryOnSurface}`}
              key={id ?? ""}
            >
              <input
                checked={picked === (id ?? "")}
                className="size-4 shrink-0"
                name={group}
                onChange={() => setPicked(id ?? "")}
                type="radio"
                value={id ?? ""}
              />
              <span className="min-w-0">{pathWords(path)}</span>
            </label>
          ))}
        </fieldset>
      )}
      {gone ? (
        <p className={`text-sm ${dangerText}`} role="alert">
          {FOLDER_WORDS.folderGone}
        </p>
      ) : null}
      {problem === undefined ? null : (
        <p className={`text-sm ${dangerText}`} role="alert">
          {problem}
        </p>
      )}
      <AppDialogActions>
        <Button onClick={onClose} pending={pending}>
          {FOLDER_WORDS.cancel}
        </Button>
        <Button
          onClick={() => {
            if (picked !== undefined && !gone) onMove(picked === "" ? null : picked);
          }}
          pending={pending}
          refused={picked === undefined || gone ? FOLDER_WORDS.choose : undefined}
          variant="primary"
        >
          {pending ? FOLDER_WORDS.moving : FOLDER_WORDS.move}
        </Button>
      </AppDialogActions>
    </AppDialog>
  );
}

export function FolderTree({
  documents,
  filter,
  folders,
  issueKey,
  refusal,
  row,
  visible,
}: {
  readonly documents: readonly ArtifactWithTrees[];
  readonly filter: string;
  readonly folders: readonly FolderV2[];
  readonly issueKey: string;
  readonly refusal: BarActionRefusal | undefined;
  readonly row: DocumentRow;
  readonly visible: readonly ArtifactWithTrees[];
}): ReactNode {
  const folds = useFolds(issueKey);
  const { unfold } = folds;
  const grips = useMediaQuery(GRIP_QUERY);
  const tree = useMemo(() => buildFolderTree(folders, documents), [folders, documents]);
  const flatTree = useMemo(
    () => (filter === "" ? tree : buildFolderTree(folders, visible)),
    [filter, folders, tree, visible]
  );
  const listed = useMemo(() => new Set(documents.map(({ id }) => id)), [documents]);
  const [chosen, setSelection] = useState<Selection>(NOTHING);
  const selection = selectionNow(chosen, tree, listed);
  const [chooser, setChooser] = useState<Chooser | null>(null);
  const [dragging, setDragging] = useState<Selection | null>(null);
  const [dropAt, setDropAt] = useState<string | null | undefined>(undefined);
  const [focusAfter, setFocusAfter] = useState<FocusAfter | null>(null);
  const [dropProblem, setDropProblem] = useState<string | undefined>(undefined);
  const moves = useMoveItems(issueKey);
  const box = useRef<HTMLDivElement>(null);
  const menuByKey = useRef(false);

  useEffect(() => {
    const shown = takeShownDocument(issueKey);
    const home = shown === undefined ? null : tree.folderOf(shown);
    if (shown === undefined || home === null) return;
    unfold(folderChain(home));
    setFocusAfter({ id: shown, on: "link" });
  }, [issueKey, tree, unfold]);

  useEffect(() => {
    if (focusAfter === null) return;
    const row = box.current?.querySelector(`[${ROW_ATTRIBUTE}="${CSS.escape(focusAfter.id)}"]`);
    const mark = row?.querySelector<HTMLElement>(
      focusAfter.on === "link" ? "a[href]" : '[role="checkbox"]'
    );
    if (mark === null || mark === undefined) return;
    mark.focus();
    setFocusAfter(null);
  });

  const nameOf = (id: string) =>
    tree.node(id)?.folder.name ?? documents.find((document) => document.id === id)?.name ?? id;

  const move = async (items: Selection, destination: string | null, fromSelection: boolean) => {
    if (refusal !== undefined) {
      setDropProblem(refusal.words);
      return;
    }
    setDropProblem(undefined);
    const plan = plannedMove(tree, items, destination);
    if (plan.documents.length + plan.folders.length === 0) {
      setChooser(null);
      return;
    }
    const moved = await moves.move(plan, destination, nameOf);
    if (!moved) return;
    setChooser(null);
    if (fromSelection) setSelection(NOTHING);
    if (destination !== null) folds.unfold(folderChain(tree.node(destination) ?? null));
    const first = plan.folders[0] ?? plan.documents[0];
    setFocusAfter(first === undefined ? null : { id: first, on: "checkbox" });
  };

  const acts: TreeActs = {
    dragging,
    drop: (event, destination) => {
      event.preventDefault();
      event.stopPropagation();
      const items = dragging;
      setDragging(null);
      setDropAt(undefined);
      if (items !== null) void move(items, destination, items === selection);
    },
    dropAt,
    folds,
    grips,
    issueKey,
    onDelete: (node) => {
      const first = rowsOf(node)[0];
      setFocusAfter(first === undefined ? null : { id: first.id, on: "checkbox" });
    },
    openChooser: (items) => {
      if (refusal !== undefined) return;
      moves.clearProblem();
      setChooser({ fromSelection: false, items });
    },
    refusal,
    row,
    select: (id, kind) => {
      const next = new Map(selection);
      if (!next.delete(id)) next.set(id, kind);
      setSelection(next);
    },
    selection,
    setDropAt,
    startDrag: (event, id, kind) => {
      const items = selection.has(id) ? selection : new Map([[id, kind]]);
      event.dataTransfer.setData(DOCUMENTS_DRAG_TYPE, JSON.stringify([...items.keys()]));
      event.dataTransfer.effectAllowed = "move";
      setDragging(items);
    },
    stopDrag: () => {
      setDragging(null);
      setDropAt(undefined);
    },
  };

  const onKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (inputMethodKey(event)) return;
    if (event.key === "ContextMenu" || (event.key === "F10" && event.shiftKey)) {
      const trigger = rowMenuOf(event.target);
      if (trigger === null) return;
      event.preventDefault();
      menuByKey.current = event.key === "ContextMenu";
      trigger.click();
      return;
    }
    if (event.key !== "Escape" || selection.size === 0) return;
    if (chooser !== null || event.target instanceof HTMLInputElement) return;
    event.stopPropagation();
    setSelection(NOTHING);
  };

  const onKeyUp = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.key !== "ContextMenu" || !menuByKey.current) return;
    menuByKey.current = false;
    event.preventDefault();
  };

  const flatRows = filter === "" ? null : matchingRows(flatTree, filter);
  const problem = dropProblem ?? (chooser === null ? moves.problem : undefined);
  const count = counted(selection);

  return (
    <Acts.Provider value={acts}>
      <TreeOf.Provider value={tree}>
        {/* biome-ignore lint/a11y/noStaticElementInteractions: Escape here ends the selection, as the list's own keys do, and Shift+F10 or the Menu key opens the focused row's menu */}
        <div
          className="min-w-0 space-y-2 sm:pb-[var(--selection-bar-top,0px)]"
          onKeyDown={onKeyDown}
          onKeyUp={onKeyUp}
          ref={box}
        >
          <SelectionBar
            count={selection.size}
            label={FOLDER_WORDS.selection}
            marked={() =>
              [...selection.keys()].flatMap((id) => {
                const mark = box.current?.querySelector(`[${ROW_ATTRIBUTE}="${CSS.escape(id)}"]`);
                return mark === null || mark === undefined ? [] : [mark];
              })
            }
            notice={chooser === null ? problem : undefined}
            size="compact"
            state={selection.size === 0 ? undefined : `${itemWords(count)} selected`}
          >
            <StepButton
              onClick={() => {
                if (refusal === undefined) {
                  moves.clearProblem();
                  setChooser({ fromSelection: true, items: selection });
                }
              }}
              pending={moves.pending}
              refused={refusal?.words}
            >
              {moves.pending ? FOLDER_WORDS.moving : FOLDER_WORDS.move}
            </StepButton>
            <StepButton onClick={() => setSelection(NOTHING)} pending={moves.pending}>
              {FOLDER_WORDS.clear}
            </StepButton>
          </SelectionBar>
          {selection.size === 0 && problem !== undefined ? (
            <p className={`text-sm ${dangerText}`} role="alert">
              {problem}
            </p>
          ) : null}
          {moves.pending && selection.size === 0 ? (
            <p className={`text-sm ${textMutedOnSurface}`} role="status">
              {FOLDER_WORDS.moving}
            </p>
          ) : null}
          {dragging === null ? null : (
            <div
              className={`rounded-md border border-dashed px-3 py-3 text-sm ${
                dropAt === null ? `${calloutInfoBorder} ${calloutInfoBg}` : borderDefault
              }`}
              data-drop-top=""
              {...dropProps(acts, null, true)}
            >
              {FOLDER_WORDS.drop}
            </div>
          )}
          {flatRows === null ? (
            <Level level={tree} nested={false} />
          ) : (
            <Rows flat nested={false} rows={flatRows} tree={flatTree} />
          )}
          {chooser === null ? null : (
            <MoveChooser
              items={chooser.items}
              onClose={() => setChooser(null)}
              onMove={(destination) => void move(chooser.items, destination, chooser.fromSelection)}
              pending={moves.pending}
              problem={moves.problem}
              targets={moveTargets(tree, movedFoldersOf(chooser.items))}
            />
          )}
        </div>
      </TreeOf.Provider>
    </Acts.Provider>
  );
}
