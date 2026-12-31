import { type BarSize, Chip, type ChipTone, CONTROL_ROW } from "@legion/design/ui";
import { useState } from "react";

export const title = "Chips";

const SIZES: readonly BarSize[] = ["comfortable", "compact", "toolbar"];
const TONES: readonly ChipTone[] = ["neutral", "muted", "danger"];

export function Page() {
  const [chosen, setChosen] = useState<readonly string[]>([]);
  const [presses, setPresses] = useState(0);
  const press = () => setPresses((count) => count + 1);
  const choose = (name: string) =>
    setChosen((names) =>
      names.includes(name) ? names.filter((one) => one !== name) : [...names, name]
    );
  return (
    <div className="flex flex-col gap-6">
      <h1 className="text-xl font-semibold">Chips</h1>
      <p role="status">Presses: {presses}</p>
      {SIZES.map((size) => (
        <section aria-label={size} className="flex flex-col gap-4" key={size}>
          <h2 className="font-semibold">{size}</h2>
          <div className={CONTROL_ROW}>
            {TONES.map((tone) => (
              <Chip
                key={tone}
                label={`Choose ${tone}`}
                onClick={() => choose(`${size} ${tone}`)}
                selected={chosen.includes(`${size} ${tone}`)}
                size={size}
                tone={tone}
              />
            ))}
          </div>
          <div className={CONTROL_ROW}>
            {TONES.map((tone) => (
              <Chip
                key={tone}
                label={`Selected ${tone}`}
                onClick={press}
                selected
                size={size}
                tone={tone}
              />
            ))}
          </div>
          <div className={CONTROL_ROW}>
            <Chip label="No choice" onClick={press} size={size} />
            <Chip label="Type: Question" onClick={press} removable selected size={size} />
            <Chip aria-disabled label="Held" selected={false} size={size} />
            <Chip aria-disabled label="Held, selected" selected size={size} />
          </div>
          <div className="w-48">
            <Chip
              label="Project: a name too long for the room"
              onClick={press}
              removable
              selected
              size={size}
              title="Project: a name too long for the room"
            />
          </div>
          <div className="w-48">
            <Chip
              field="Owner"
              label="a value too long for one line of the room"
              onClick={press}
              size={size}
            />
          </div>
        </section>
      ))}
      <fieldset disabled>
        <legend className="font-semibold">Disabled group</legend>
        <Chip label="Off" onClick={press} size="compact" />
      </fieldset>
    </div>
  );
}
