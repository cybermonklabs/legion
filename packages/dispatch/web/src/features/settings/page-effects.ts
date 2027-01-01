// What the Settings page does to the window: it names the document, and it places the section that
// its address names (the part after #) in view. This sits beside SettingsPage.tsx so that the page
// itself imports no other feature: it reads the reader's place through features/doc and names the
// document through features/shell.

import { useEffect, useRef } from "react";
import { useLocation } from "react-router-dom";

import { type PendingSections, useSectionsSettled } from "../../contributions/settings";
import { placeInView, whereTheReaderIs } from "../doc/readers-place";
import { useDocumentTitle } from "../shell/useDocumentTitle";

function fragmentId(hash: string): string | undefined {
  if (hash.length <= 1) return undefined;
  try {
    return decodeURIComponent(hash.slice(1));
  } catch {
    return undefined;
  }
}

/**
 * Names the document, and places the section that the address names in view: once as the address
 * changes, and once more when the page's pending sections (`useSettingsSectionPending`) next
 * settle, since a section that draws late moves the sections below it. The second placement is
 * left out when the reader has moved the page since the first.
 */
export function useSettingsPageEffects(sections: PendingSections): void {
  useDocumentTitle("Settings · Dispatch");
  const { hash } = useLocation();
  const settled = useSectionsSettled(sections);
  const seenSettled = useRef(settled);
  const correction = useRef<{ id: string; leftAt: number; readerMoved: boolean } | null>(null);
  useEffect(() => {
    correction.current = null;
    const id = fragmentId(hash);
    const target = id === undefined ? null : document.getElementById(id);
    if (id === undefined || target === null) return;
    placeInView(target);
    const pending = { id, leftAt: whereTheReaderIs(null), readerMoved: false };
    correction.current = pending;
    const moved = () => {
      pending.readerMoved = true;
    };
    const scrolled = () => {
      if (Math.abs(whereTheReaderIs(null) - pending.leftAt) > 1) pending.readerMoved = true;
    };
    window.addEventListener("wheel", moved, { passive: true });
    window.addEventListener("touchmove", moved, { passive: true });
    window.addEventListener("keydown", moved);
    window.addEventListener("scroll", scrolled, { passive: true });
    return () => {
      window.removeEventListener("wheel", moved);
      window.removeEventListener("touchmove", moved);
      window.removeEventListener("keydown", moved);
      window.removeEventListener("scroll", scrolled);
    };
  }, [hash]);
  useEffect(() => {
    if (seenSettled.current === settled) return;
    seenSettled.current = settled;
    const pending = correction.current;
    if (pending === null) return;
    correction.current = null;
    if (pending.readerMoved) return;
    const target = document.getElementById(pending.id);
    if (target !== null) placeInView(target);
  }, [settled]);
}
