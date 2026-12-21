import { type ReactNode, useEffect, useId, useRef, useState } from "react";

import { inputMethodKey } from "../hooks/inputMethodKey";
import { hasFocusVisibleRing } from "../theme/classes";
import { ChevronIcon } from "./DisclosureToggle";
import type { DisplayMenuSection } from "./DisplayMenu";
import {
  FIELD_CHOICE,
  FieldGroup,
  FieldMark,
  FieldRowFace,
  FieldValue,
  fieldRowClass,
  walkFieldList,
} from "./field-list";
import { useInlinePanelEscape, useLazyPanelFocus } from "./usePanelDismiss";

function DisplayFields({ sections }: { sections: readonly DisplayMenuSection[] }): ReactNode {
  const id = useId();
  const root = useRef<HTMLDivElement>(null);
  useLazyPanelFocus(root);
  const choices = useRef<HTMLFieldSetElement>(null);
  const trigger = useRef<HTMLButtonElement | null>(null);
  const [active, setActive] = useState<string>();
  const close = () => {
    setActive(undefined);
    trigger.current?.focus();
  };
  useInlinePanelEscape(choices, active !== undefined, close);
  useEffect(() => {
    const current = choices.current;
    (
      current?.querySelector<HTMLInputElement>("input:checked") ??
      current?.querySelector<HTMLInputElement>("input")
    )?.focus();
  }, [active]);

  const groups = new Map<string | undefined, DisplayMenuSection[]>();
  for (const section of sections) {
    const group = groups.get(section.group);
    if (group === undefined) groups.set(section.group, [section]);
    else group.push(section);
  }
  return (
    // biome-ignore lint/a11y/noStaticElementInteractions: the field buttons are the controls; the wrapper moves focus between them.
    <div
      className="flex flex-col"
      onKeyDown={(event) => walkFieldList(event, root.current)}
      ref={root}
    >
      {[...groups].map(([heading, rows], index) => (
        <FieldGroup heading={heading} id={`${id}-${index}`} key={heading ?? ""} rule={index > 0}>
          {rows.map((section) => {
            const expanded = active === section.id;
            const rowId = `${id}-${section.id}`;
            const selected = section.options.find((option) => option.value === section.value);
            const choose = (value: string) => {
              if (value === section.value) section.onChosenPress?.(value);
              else section.onChange(value);
              close();
            };
            return (
              <div key={section.id}>
                <button
                  aria-description={selected?.label}
                  aria-controls={expanded ? rowId : undefined}
                  aria-expanded={expanded}
                  aria-label={section.label}
                  className={fieldRowClass(expanded)}
                  data-field-row=""
                  data-view-section=""
                  onClick={(event) => {
                    trigger.current = event.currentTarget;
                    setActive(expanded ? undefined : section.id);
                  }}
                  onKeyDown={(event) => {
                    if (event.key !== "ArrowRight" || expanded || inputMethodKey(event)) return;
                    event.preventDefault();
                    trigger.current = event.currentTarget;
                    setActive(section.id);
                  }}
                  type="button"
                >
                  <FieldRowFace
                    label={section.label ?? ""}
                    mark={<ChevronIcon expanded={expanded} />}
                    value={<FieldValue values={selected === undefined ? [] : [selected.label]} />}
                  />
                </button>
                {expanded ? (
                  <fieldset aria-label={section.label} id={rowId} ref={choices}>
                    {section.options.map((option) => {
                      const checked = option.value === section.value;
                      return (
                        <label
                          className={`${FIELD_CHOICE} relative cursor-pointer has-focus-visible:ring-2 ${hasFocusVisibleRing}`}
                          key={option.value}
                        >
                          <input
                            checked={checked}
                            className="absolute left-3 size-4 opacity-0"
                            name={rowId}
                            onChange={() => choose(option.value)}
                            onClick={checked ? () => choose(option.value) : undefined}
                            onKeyDown={(event) => {
                              if (inputMethodKey(event)) return;
                              if (event.key === "ArrowLeft") {
                                event.preventDefault();
                                close();
                              } else if (event.key === "Enter" || (event.key === " " && checked)) {
                                event.preventDefault();
                                choose(option.value);
                              } else if (event.key === "ArrowDown" || event.key === "ArrowUp") {
                                event.preventDefault();
                                const radios = Array.from(
                                  choices.current?.querySelectorAll<HTMLInputElement>("input") ?? []
                                );
                                const at = radios.indexOf(event.currentTarget);
                                radios[at + (event.key === "ArrowDown" ? 1 : -1)]?.focus();
                              }
                            }}
                            type="radio"
                            value={option.value}
                          />
                          <FieldMark checked={checked} multiple={false} />
                          <span className="truncate">{option.label}</span>
                          {option.detail}
                        </label>
                      );
                    })}
                  </fieldset>
                ) : null}
              </div>
            );
          })}
        </FieldGroup>
      ))}
    </div>
  );
}
export default DisplayFields;
