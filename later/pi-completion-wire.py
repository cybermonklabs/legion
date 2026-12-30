from pathlib import Path
import sys

root = Path(sys.argv[1])


def replace(name, old, new):
    path = root / name
    source = path.read_text()
    assert source.count(old) == 1, (name, source.count(old), old)
    path.write_text(source.replace(old, new))


replace('host-records-scenarios.ts',
        '    const first = person && operation === "after-append" ? "after-confirmRow" : operation;',
        '    const afterRow = operation === "after-append" && (person || this.selection.host === "pi");\n'
        '    const first = afterRow ? "after-confirmRow" : operation;')
replace('host-records-pi-handled.ts',
        '          boundary.name === "before-effect" ? "findRow" : boundary.name,',
        '          boundary.name === "before-effect" ? "findRow" :\n'
        '            boundary.name === "after-append" ? "after-confirmRow" : boundary.name,')
replace('host-records-pi-handled.ts',
        '      if (boundary.name !== "before-effect")\n'
        '        await scenarios.boundary(host, boundary.name, from, eventId);',
        '      if (kind === "topic" && boundary.name === "after-append") {\n'
        '        await scenarios.boundary(host, "after-confirmRow", from, eventId);\n'
        '        await host.control("after-append", "hold", eventId);\n'
        '        const completion = await scenarios.committed(host, delivery);\n'
        '        await until("the topic completion after-append boundary", async () =>\n'
        '          jsonl(await host.file("events")).slice(from).find((entry) =>\n'
        '            entry.operation === "after-append" && entry.recordIds?.includes(completion.id)\n'
        '          )\n'
        '        );\n'
        '      } else if (boundary.name !== "before-effect")\n'
        '        await scenarios.boundary(host, boundary.name, from, eventId);')
replace('host-records-pi-handled.ts',
        '  await scenarios.boundary(host, "append", from);',
        '  await scenarios.boundary(host, "append", from, JSON.parse(third.delivery.data).event_id);')
replace('host-records-pi-commands.ts',
        '  await scenarios.boundary(host, "append", from);',
        '  await scenarios.boundary(host, "append", from, JSON.parse(fourth.delivery.data).event_id);')
