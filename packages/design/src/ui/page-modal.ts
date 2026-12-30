import { holdModal, innermostOf, partsOver } from "./modals";

const EDITOR = '[contenteditable]:not([contenteditable="false"])';

const pageModals = new Set<HTMLElement>();
const covered = new Set<Element>();
let behind = new Set<Element>();
let watcher: MutationObserver | null = null;

function partsBeside(
  modal: HTMLElement,
  kept: readonly Element[],
  around: Element = document.body
): Element[] {
  return [...around.children].flatMap((part) => {
    if (part === modal || kept.includes(part)) return [];
    if (part.matches(EDITOR)) return part.contains(modal) ? [] : [part];
    return [modal, ...kept].some((one) => part.contains(one))
      ? partsBeside(modal, kept, part)
      : [part];
  });
}

function cover(part: Element): void {
  if (part.getAttribute("aria-hidden") === "true") return;
  part.setAttribute("aria-hidden", "true");
  covered.add(part);
}

function coverPage(): void {
  const modal = innermostOf(pageModals);
  behind = new Set(
    modal === null
      ? []
      : partsBeside(modal, [...partsOver(modal), ...document.querySelectorAll("[aria-live]")])
  );
  for (const part of covered) {
    if (behind.has(part)) continue;
    part.removeAttribute("aria-hidden");
    covered.delete(part);
  }
  for (const part of behind) cover(part);
}

function coverAgain(records: readonly MutationRecord[]): void {
  for (const { target } of records) {
    if (target instanceof Element && behind.has(target)) cover(target);
  }
}

export function holdPageModal(modal: HTMLElement): () => void {
  const releaseModal = holdModal(modal);
  pageModals.add(modal);
  if (watcher === null) {
    watcher = new MutationObserver(coverAgain);
    watcher.observe(document.body, {
      attributeFilter: ["aria-hidden"],
      attributes: true,
      subtree: true,
    });
  }
  coverPage();
  return () => {
    releaseModal();
    pageModals.delete(modal);
    if (pageModals.size === 0) {
      watcher?.disconnect();
      watcher = null;
    }
    coverPage();
  };
}
