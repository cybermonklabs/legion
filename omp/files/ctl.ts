const [file, from, to] = process.argv.slice(2);
const text = await Bun.file(file!).text();
const one = (t: string) => t.replaceAll("\\n", "\n").replaceAll("\\t", "\t");
if (text.split(one(from!)).length !== 2) throw new Error(`${text.split(one(from!)).length - 1} places for ${from}`);
await Bun.write(file!, text.replace(one(from!), () => one(to!)));
