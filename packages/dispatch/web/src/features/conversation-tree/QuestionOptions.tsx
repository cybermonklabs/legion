import { useQuery } from "@tanstack/react-query";
import type { KeyboardEvent, ReactNode } from "react";

import { issueAsksQuery } from "../../api/queries";
import { useAnswerPick } from "../inbox/answer-drafts";

export const OPTION_PICK = "data-tree-pick";

export function QuestionOptions({
  askId,
  issueKey,
  pickable,
  answering,
}: {
  readonly askId: string;
  readonly issueKey: string;
  readonly pickable: boolean;
  readonly answering: boolean;
}): ReactNode {
  const asks = useQuery(issueAsksQuery(issueKey));
  const [pick, setPick] = useAnswerPick(askId);
  const ask = asks.data?.find((row) => row.id === askId);
  const options = ask?.options ?? [];
  if (ask === undefined || options.length === 0) return null;
  const choosing = answering && ask.state === "open";
  const chosen = new Set(choosing ? pick.selected : (ask.answer?.selected ?? []));
  const choose = (label: string) =>
    setPick((current) => {
      const has = current.selected.includes(label);
      const selected = ask.multiple
        ? has
          ? current.selected.filter((each) => each !== label)
          : [...current.selected, label]
        : [label];
      return { ...current, other: false, selected };
    });
  const keyDown = (event: KeyboardEvent<HTMLLIElement>, index: number) => {
    const step =
      event.key === "ArrowDown" || event.key === "ArrowRight"
        ? 1
        : event.key === "ArrowUp" || event.key === "ArrowLeft"
          ? -1
          : 0;
    const label = options[index]?.label;
    if (label === undefined) return;
    if (step === 0) {
      if (event.key !== "Enter" && event.key !== " ") return;
      event.preventDefault();
      event.stopPropagation();
      if (event.key === " " || (!ask.multiple && !chosen.has(label))) choose(label);
      if (event.key !== "Enter") return;
      const row = event.currentTarget.closest("[data-tree-row]");
      requestAnimationFrame(() =>
        row?.querySelector<HTMLFormElement>("form[data-tree-answering]")?.requestSubmit()
      );
      return;
    }
    event.preventDefault();
    event.stopPropagation();
    const next = (index + step + options.length) % options.length;
    const target = event.currentTarget.parentElement?.children.item(next);
    if (target instanceof HTMLElement) target.focus();
    const nextLabel = options[next]?.label;
    if (!ask.multiple && nextLabel !== undefined) choose(nextLabel);
  };
  const stop = Math.max(
    0,
    options.findIndex((option) => chosen.has(option.label))
  );
  return (
    <ul
      className="mt-1 text-sm text-page-muted"
      data-tree-options={askId}
      {...(choosing
        ? { "aria-label": ask.question, role: ask.multiple ? "group" : "radiogroup" }
        : {})}
    >
      {options.map((option, index) => {
        const picked = chosen.has(option.label);
        return (
          <li
            className={`flex items-start ${pickable || choosing ? "cursor-pointer" : ""}`}
            data-tree-option={picked ? "chosen" : ""}
            key={option.label}
            {...(choosing
              ? {
                  "aria-checked": picked,
                  onClick: (event: { stopPropagation: () => void }) => {
                    event.stopPropagation();
                    choose(option.label);
                  },
                  onKeyDown: (event: KeyboardEvent<HTMLLIElement>) => keyDown(event, index),
                  role: ask.multiple ? "checkbox" : "radio",
                  tabIndex: ask.multiple || index === stop ? 0 : -1,
                }
              : pickable
                ? { [OPTION_PICK]: option.label }
                : {})}
          >
            <span
              aria-hidden
              className={`mr-2 shrink-0 ${picked ? "text-page-decision" : "text-page-quiet"}`}
            >
              {picked ? "●" : "○"}
            </span>
            <span className="min-w-0 [overflow-wrap:anywhere]">
              <span className="inline-grid">
                <span aria-hidden className="invisible col-start-1 row-start-1 font-semibold">
                  {option.label}
                </span>
                <span
                  className={`col-start-1 row-start-1 ${picked ? "font-semibold text-page-decision" : "text-page-ink"}`}
                  data-tree-option-label=""
                >
                  {option.label}
                </span>
              </span>
              {option.description === undefined || option.description === "" ? null : (
                <span data-tree-option-description="">{` ${option.description}`}</span>
              )}
            </span>
          </li>
        );
      })}
    </ul>
  );
}
