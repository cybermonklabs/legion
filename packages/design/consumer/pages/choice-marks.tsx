import { ChoiceMark, type ChoiceMarkProps } from "@legion/design/ui";
import { useId } from "react";

export const title = "Choice marks";

const OPTIONS = [
  ["Ship", "The fix goes out with the next release."],
  ["Hold", "The release waits for the fix."],
] as const;

function Options({ label, ...mark }: Pick<ChoiceMarkProps, "size" | "type"> & { label: string }) {
  const id = useId();
  return (
    <fieldset className="flex flex-col gap-2" name={label}>
      <legend className="pb-2 text-sm font-semibold">{label}</legend>
      {OPTIONS.map(([option, description], index) => (
        <label
          className="flex cursor-pointer items-start gap-3 text-sm"
          htmlFor={`${id}${option}`}
          key={option}
        >
          <ChoiceMark {...mark} defaultChecked={index === 0} id={`${id}${option}`} name={id} />
          <span>
            <strong>{option}</strong>
            <span className="block text-text-muted">{description}</span>
          </span>
        </label>
      ))}
    </fieldset>
  );
}

export function Page() {
  return (
    <div className="flex max-w-md flex-col gap-6">
      <h1 className="text-xl font-semibold">{title}</h1>
      <Options label="One answer" type="radio" />
      <Options label="Several answers" type="checkbox" />
      <Options label="One answer, small" size="small" type="radio" />
      <Options label="Several answers, small" size="small" type="checkbox" />
    </div>
  );
}
