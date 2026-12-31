import { Kbd, Radio, RadioGroup } from "@legion/design/ui";
import { type FormEvent, useId, useState } from "react";

export const title = "Radio rows";

const ANSWERS = [
  { value: "ship", name: "Ship it", more: "The checks have passed.", digit: "1" },
  { value: "wait", name: "Wait a day", more: "The reader answers tomorrow.", digit: "2" },
] as const;

const HELD_ANSWERS = [
  { value: "merge", name: "Merge it", more: "Two people agreed.", digit: "3" },
  { value: "close", name: "Close it", more: "Nobody needs it now.", digit: "4" },
] as const;

interface AnswerRowsProps {
  readonly answer: string;
  readonly answers: typeof ANSWERS | typeof HELD_ANSWERS;
  readonly held?: true;
  readonly onReselect: () => void;
}

function AnswerRows({ answer, answers, held, onReselect }: AnswerRowsProps) {
  const words = useId();
  return answers.map(({ digit, more, name, value }) => (
    <label
      className="flex min-h-11 w-full cursor-pointer items-start gap-2 rounded-lg border border-border p-3 has-data-checked:border-primary"
      data-answer={value}
      htmlFor={`${words}-${value}-radio`}
      key={value}
    >
      <Radio
        aria-disabled={held}
        aria-labelledby={`${words}-${value}`}
        data-digit={digit}
        id={`${words}-${value}-radio`}
        label={name}
        labelHidden
        onClick={() => {
          if (answer === value) onReselect();
        }}
        value={value}
      />
      <span className="min-w-0 flex-1" id={`${words}-${value}`}>
        <b>{name}</b> <em>{more}</em>
      </span>
      <Kbd>{digit}</Kbd>
    </label>
  ));
}

export function Page() {
  const [sent, setSent] = useState(0);
  const [reselected, setReselected] = useState(0);
  const [answer, setAnswer] = useState("wait");
  const reselect = () => setReselected((count) => count + 1);
  const send = (event: FormEvent) => {
    event.preventDefault();
    setSent((count) => count + 1);
  };
  return (
    <div className="flex max-w-md flex-col gap-6 text-sm">
      <h1 className="text-xl font-semibold">{title}</h1>
      <form className="flex flex-col gap-2" onSubmit={send}>
        <RadioGroup label="Answer" labelHidden onValueChange={setAnswer} value={answer}>
          <AnswerRows answer={answer} answers={ANSWERS} onReselect={reselect} />
        </RadioGroup>
        <button className="hidden" type="submit">
          Send
        </button>
      </form>
      <form className="flex flex-col gap-2" onSubmit={send}>
        <RadioGroup label="Held answer" onValueChange={setAnswer} readOnly value="merge">
          <AnswerRows answer="merge" answers={HELD_ANSWERS} held onReselect={reselect} />
          <Radio aria-disabled label="Ask again" onClick={reselect} value="again" />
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
