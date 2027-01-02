import { type MouseEvent, useState } from "react";

import { copyText } from "../../lib/clipboard";
import { isTreeNodeRoute, parseDispatchReference } from "../refs/routes";
import type { AssembledTree, TreeRow } from "./assemble";
import { nodeAddress } from "./conversation-wire";
import { ROW_ATTRIBUTE } from "./row-name";
import { useSteadyHands } from "./steady-rows";
import { IN_ANSWER } from "./TreeAnswer";
import type { BulletAct, BulletItem } from "./TreeBulletMenu";
import { rowDomId } from "./TreeRow";
import { rowReference } from "./tree-reference";
import { TREE_WORDS } from "./tree-words";
import type { TreePlace } from "./useTreePlace";

interface RowPressInput
  extends Pick<
    TreePlace,
    "focusRowSoon" | "folded" | "select" | "setSelected" | "showRow" | "toggleFold" | "zoomTo"
  > {
  readonly issueKey: string;
  readonly tree: AssembledTree;
  say(id: string, words: string | undefined): void;
}

interface MenuHands {
  closeMenu(id: string): void;
  menuAct(id: string, act: BulletAct): TreeRow | undefined;
}

export interface RowPress extends MenuHands {
  readonly copySaid: string;
  readonly menuRow: string | null;
  menuItems(row: TreeRow): readonly BulletItem[];
  press(
    event: MouseEvent<HTMLDivElement>
  ): { readonly id: string; readonly target: Element } | undefined;
}

export function useRowPress({
  focusRowSoon,
  folded,
  issueKey,
  say,
  select,
  setSelected,
  showRow,
  toggleFold,
  tree,
  zoomTo,
}: RowPressInput): RowPress {
  const [menuRow, setMenuRow] = useState<string | null>(null);
  const [copySaid, setCopySaid] = useState("");
  const { closeMenu, menuAct } = useSteadyHands<MenuHands>({
    closeMenu: (id) => {
      setMenuRow((now) => (now === id ? null : now));
      if (document.activeElement?.id !== rowDomId(id)) focusRowSoon(id);
    },
    menuAct: (id, act) => {
      setMenuRow(null);
      const row = tree.rows.get(id);
      if (row === undefined) return undefined;
      if (act === "fold") {
        toggleFold(id);
        select(id, false);
        return undefined;
      }
      if (act === "zoom") {
        select(id, false);
        zoomTo(id);
        return undefined;
      }
      if (act !== "copy") return row;
      select(id, false);
      const reference = rowReference(row.node, issueKey);
      if (reference === undefined) return undefined;
      setCopySaid("");
      void copyText(reference).then((copied) => {
        say(id, copied ? undefined : TREE_WORDS.notes.copyFailed);
        setCopySaid(copied ? TREE_WORDS.notes.copied : "");
      });
      return undefined;
    },
  });
  return {
    closeMenu,
    copySaid,
    menuAct,
    menuItems: (row) => {
      const items: BulletItem[] = [];
      if (row.children.length > 0) {
        const shut = folded.has(row.id);
        items.push({
          act: "fold",
          keys: shut ? "→" : "←",
          words: shut ? TREE_WORDS.menu.unfold : TREE_WORDS.menu.fold,
        });
      }
      if (rowReference(row.node, issueKey) !== undefined) {
        items.push({ act: "copy", words: TREE_WORDS.menu.copy });
      }
      items.push({ act: "zoom", keys: ".", words: TREE_WORDS.menu.zoom });
      return items;
    },
    menuRow,
    press: (event) => {
      const { target } = event;
      if (!(target instanceof Element)) return undefined;
      const picked = target.closest("a[href]")?.getAttribute("data-tree-select");
      if (picked != null) {
        event.preventDefault();
        showRow(picked);
        return undefined;
      }
      const cited = target.closest("[data-dispatch-ref]")?.getAttribute("data-dispatch-ref");
      const route = parseDispatchReference(cited ?? "");
      if (isTreeNodeRoute(route)) {
        event.preventDefault();
        const named = tree.byAddress.get(nodeAddress(route));
        if (named !== undefined) showRow(named);
        return undefined;
      }
      if (target.closest('[role="option"], [role="listbox"]') !== null) return undefined;
      const id = target.closest(`[${ROW_ATTRIBUTE}]`)?.getAttribute(ROW_ATTRIBUTE);
      if (id == null) return undefined;
      if (target.closest("[data-tree-bullet]") !== null) {
        setSelected(id);
        if (menuRow === id) closeMenu(id);
        else setMenuRow(id);
        return undefined;
      }
      if (target.closest("[data-fold-mark]") !== null) toggleFold(id);
      if (target.closest(`textarea, button, a, input, label, ${IN_ANSWER}`) !== null) {
        setSelected(id);
        return undefined;
      }
      return { id, target };
    },
  };
}
