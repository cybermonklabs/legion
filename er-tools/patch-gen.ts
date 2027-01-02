import { readFileSync, writeFileSync } from "node:fs";
const path = process.argv[2];
let source = readFileSync(path, "utf8");
const swap = (from: string, to: string) => {
  if (source.split(from).length !== 2) throw new Error(`not once: ${from}`);
  source = source.replace(from, () => to);
};
swap("made.Guard = guard(gen.Guard(doc))", "made.Guard = unguarded()");
swap('\tRefused  *refusedJSON           `json:"refused,omitempty"`\n', '\tRefused  *refusedJSON           `json:"refused,omitempty"`\n\tOthers   []edit                 `json:"others,omitempty"`\n');
swap("\tsecond := timed(1, func()", `\tif !recorded && made.err == nil {
		if asked.Refused, made.err = refusedOf(asked.Name, asked.Answer.Refusal); made.err != nil {
			return made
		}
		opens := asked.opensBlocks()
		for chosen := 1; chosen < 1<<len(opens); chosen++ {
			other := edit{Ops: []model.EditOp{}}
			whole := asked
			for at, index := range opens {
				if chosen&(1<<at) != 0 {
					whole.AsText = append(whole.AsText, index)
				}
			}
			if other.Answer, made.err = whole.answeredInGo(ctx); made.err != nil {
				return made
			}
			if other.Refused, made.err = refusedOf(asked.Name, other.Answer.Refusal); made.err != nil {
				return made
			}
			asked.Others = append(asked.Others, other)
		}
	}
	second := timed(1, func()`);
writeFileSync(path, source);
