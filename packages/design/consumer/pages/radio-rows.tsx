import { Kbd, Radio, RadioGroup } from "@legion/design/ui";
import { useId, useState } from "react";

export const title = "Radio rows";

const ANSWERS = [
  { value: "ship", name: "Ship it", more: "The checks have passed.", digit: "1" },
  { value: "wait", name: "Wait a day", more: "The reader answers tomorrow.", digit: "2" },
] as const;

export function Page() {
  const [sent, setSent] = useState(0);
  const [reselected, setReselected] = useState(0);
  const [answer, setAnswer] = useState("wait");
  const words = useId();
  return (
    <div className="flex max-w-md flex-col gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <form
        className="flex flex-col gap-2"
        onSubmit={(event) => {
          event.preventDefault();
          setSent((count) => count + 1);
        }}
      >
        <RadioGroup label="Answer" labelHidden onValueChange={setAnswer} value={answer}>
          <div className="flex w-full flex-col gap-2">
            {ANSWERS.map(({ digit, more, name, value }) => (
              <label
                className="flex min-h-11 cursor-pointer items-start gap-2 rounded-lg border border-border p-3 has-data-checked:border-primary"
                data-answer={value}
                key={value}
              >
                <Radio
                  aria-labelledby={`${words}-${value}`}
                  data-digit={digit}
                  label={name}
                  labelHidden
                  onClick={() => {
                    if (answer === value) setReselected((count) => count + 1);
                  }}
                  value={value}
                />
                <span className="min-w-0 flex-1" id={`${words}-${value}`}>
                  <b>{name}</b> <em>{more}</em>
                </span>
                <Kbd>{digit}</Kbd>
              </label>
            ))}
          </div>
        </RadioGroup>
        <button className="hidden" type="submit">
          Send
        </button>
      </form>
      <p role="status">
        Answer: {answer}. Reselected: {reselected}. Sent: {sent}.
      </p>
      <RadioGroup defaultValue="CORE-1" label="Parent" labelHidden>
        <table>
          <tbody>
            {["CORE-1", "CORE-2"].map((name) => (
              <tr key={name}>
                <td className="px-2 py-2">
                  <Radio label={`Choose ${name}`} labelHidden value={name} />
                </td>
                <td className="px-2 py-2">
                  {name}
                  <br />
                  Open
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </RadioGroup>
    </div>
  );
}
