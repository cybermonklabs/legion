import type { ReactNode } from "react";

import { StatusGlyph } from "../../components/StatusGlyph";
import { checkboxAccent } from "../../theme/classes";
import { textPrimaryOnCanvas, textSecondaryOnCanvas } from "../../theme/shell-classes";
import { issueStatuses } from "../project/board-model";
import {
  PROTOTYPE_CHOICE_WORDS,
  PROTOTYPE_CHOICES,
  type PrototypeChoice,
  type PrototypeChoiceName,
  usePrototypeChoice,
} from "../prototype/prototype-choices";
import { useIssuePageChoice } from "./choice";

/** Settings' Preview section: the one control that turns the new issue page on or off for the
 *  reader, in this browser. The issue page itself holds no such control. */
export function IssuePagePreference(): ReactNode {
  const [choice, choose] = useIssuePageChoice();
  return (
    <section aria-labelledby="issue-page-preview-heading">
      <h2
        className={`text-xl font-semibold ${textPrimaryOnCanvas}`}
        id="issue-page-preview-heading"
      >
        Preview
      </h2>
      <label className={`mt-3 flex items-center gap-2 text-sm font-medium ${textPrimaryOnCanvas}`}>
        <input
          aria-describedby="issue-page-preview-note"
          checked={choice === "outline"}
          className={`size-4 shrink-0 rounded ${checkboxAccent}`}
          onChange={(event) => choose(event.target.checked ? "outline" : "tabs")}
          type="checkbox"
        />
        New issue page
      </label>
      <p className={`mt-1 pl-6 text-sm ${textSecondaryOnCanvas}`} id="issue-page-preview-note">
        Shows an issue as the new page, which is not finished. Kept in this browser.
      </p>
      <PrototypeChoices />
    </section>
  );
}

/** The prototype's two proposals (dispatch://INFRA-6758 R3), each a choice the reader makes
 *  here and every surface that draws it reads, kept in this browser (`prototype-choices.ts`). */
function PrototypeChoices(): ReactNode {
  return (
    <div className="mt-6 space-y-4" data-prototype-choices="">
      {(Object.keys(PROTOTYPE_CHOICES) as PrototypeChoiceName[]).map((name) => (
        <PrototypeChoiceGroup key={name} name={name} />
      ))}
    </div>
  );
}

function PrototypeChoiceGroup({ name }: { name: PrototypeChoiceName }): ReactNode {
  const [value, choose] = usePrototypeChoice(name);
  const words = PROTOTYPE_CHOICE_WORDS[name];
  return (
    <fieldset>
      <legend className={`text-sm font-semibold ${textPrimaryOnCanvas}`}>{words.label}</legend>
      {(PROTOTYPE_CHOICES[name] as readonly string[]).map((option) => (
        <label
          className={`mt-1 flex items-center gap-2 text-sm ${textSecondaryOnCanvas}`}
          key={option}
        >
          <input
            checked={value === option}
            className={`size-4 shrink-0 ${checkboxAccent}`}
            data-prototype-choice={`${name}:${option}`}
            name={`prototype-${name}`}
            onChange={() => choose(option as never)}
            type="radio"
          />
          {(words.values as Record<string, string>)[option]}
          {name === "statusIcons" ? (
            <span className="inline-flex gap-1">
              {issueStatuses.map((status) => (
                <StatusGlyph
                  key={status}
                  set={option as PrototypeChoice<"statusIcons">}
                  status={status}
                />
              ))}
            </span>
          ) : null}
        </label>
      ))}
    </fieldset>
  );
}
