"""Writes the two files of migration 20270101215100 for a head.

usage: python3 -I fifth.py <commit or tree> <new directory>

It takes the newest text of each function *_row_security_propagate from the migrations of the head, in the order in
which an empty database runs them: the last baseline, then by number each file that it does not cover (PlanRun in
internal/pgmigrate/baseline.go). So a file with a lower number than the baseline can hold the newest text. It
keeps those that pass keys on to ask_followers or going_events, takes those parts out for the up file
and writes the whole text in the down file. It stops where a text does not have the shape that it knows.
"""
import io, os, re, subprocess, sys, tarfile

GIT = ['git', '--git-dir=' + os.environ.get('G', '/legion/repos/github.com/cybermonklabs/legion/.git')]
DIR = 'packages/envoy/internal/dispatch/store/migrations/'
VERSION, NAME = '20270101215100', '20270101215100_key_fill_leaves_followers_and_frames'
TABLES = ('ask_followers', 'going_events')
UP_HEAD = """\
-- The key fill walks going_events and ask_followers no more, and a change of a question, a request or a cited item passes
-- its keys on to them no more. A later release drops both tables. This file locks neither.
--
-- Their own triggers stay: a row that a server of the release before writes gets its keys with the write.
--
-- The rows of key_fills stay, as done. A server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. The two rows come in the order in which such a server adds them, so the two never wait
-- for each other.
insert into public.key_fills (table_name, done_at) values ('going_events', now()), ('ask_followers', now())
  on conflict (table_name) do update set done_at = excluded.done_at where key_fills.done_at is null;
"""
FOLLOWERS = """\
update public.ask_followers follower set project_key = follower.project_key
  from public.asks ask where ask.id = follower.ask_id and follower.project_key is distinct from ask.project_key;
"""
DOWN_HEAD = """\
-- Run by hand, in one transaction, while both tables stand and only servers of the release before run. Until it has run,
-- start no key fill, let no paused one go on, and switch no row access on: a question that changes its project leaves its
-- followers in the former one.
--
-- A question whose transaction was open meanwhile left its followers behind too. So run this once more after the commit:
""" + ''.join('--   ' + line + '\n' for line in FOLLOWERS.splitlines()) + """\
--
-- A row of going_events lives for an hour, and needs no such update.
--
-- lock_timeout stays below deadlock_timeout, 1 s by default. So where a save and this file wait for each other, this file
-- ends and the save goes on. Nothing has changed then: run the file again.
set local lock_timeout = '500ms';
"""
DOWN_TAIL = FOLLOWERS + """\
update public.key_fills set next_block = 0, stale = 0, done_at = null where table_name in ('ask_followers', 'going_events');
delete from public.schema_migrations where version = """ + VERSION + ";\n"
FUNCTION = re.compile(r'create (?:or replace )?function public\.(\w+_row_security_propagate)\(\) returns trigger(.*?)\bas (\$\w*\$)\n(.*?)\3;\n', re.S | re.I)


def head_of(name, options):
    """The head of a function as the files after the baseline write it. A baseline writes the one of pg_dump."""
    told = re.sub(r"[\s']+", ' ', options.lower().replace(' to ', ' = ')).replace(' ,', ',').replace(' volatile', '').strip()
    search = 'language plpgsql security definer set search_path = pg_catalog, public, pg_temp'
    plan = ' set plan_cache_mode = force_generic_plan'
    if told not in (search, search + plan):
        sys.exit(f'{name}: this program does not know the options: {told}')
    return (f'create or replace function public.{name}() returns trigger\nlanguage plpgsql volatile' + search[len('language plpgsql'):]
            + told[len(search):] + ' as $$\n')


def without(name, text):
    out, depth, cutting = [], 0, False
    for line in text.splitlines(keepends=True):
        opens = line.startswith('if ') and line.rstrip().endswith(' then')
        if not cutting and opens and any(f"'{table}' = any(started)" in line for table in TABLES):
            cutting, depth = True, 0
        if cutting:
            depth += opens - (line.strip() == 'end if;')
            cutting = depth > 0
            continue
        out.append(re.sub(r'array\[[^]]*\]', lambda m: 'array[' + ', '.join(
            entry for entry in m[0][6:-1].split(', ') if entry.strip("'") not in TABLES) + ']', line))
    left = ''.join(out)
    if cutting or any(table in left for table in TABLES):
        sys.exit(f'{name}: a part of {TABLES} has a shape that this program does not know')
    return left


def in_order(files):
    """The up files as an empty database runs them, each with its text."""
    baselines = [file for file in sorted(files) if files[file].startswith('-- pgmigrate:baseline\n')]
    if not baselines:
        return sorted(files.items())
    covered = set(re.findall(r'^-- pgmigrate:covers (\S+\.up\.sql) ', files[baselines[-1]], re.M))
    if not covered:
        sys.exit(f'{baselines[-1]}: this program finds no file that it covers')
    rest = [file for file in sorted(files) if file not in covered and file not in baselines]
    return [(file, files[file]) for file in baselines[-1:] + rest]


def main(head, out):
    newest, files = {}, {}
    with tarfile.open(fileobj=io.BytesIO(subprocess.run(GIT + ['archive', head, DIR], check=True, capture_output=True).stdout)) as tree:
        for member in tree:
            file = os.path.basename(member.name)
            if file.endswith('.up.sql') and not file.startswith(VERSION):
                files[file] = tree.extractfile(member).read().decode()
    for file, text in in_order(files):
        for name, options, _, body in FUNCTION.findall(text):
            if '$$' in body:
                sys.exit(f'{name}: its text has a $$')
            newest[name] = (file, head_of(name, options) + body + f'$$;\nrevoke all on function public.{name}() from public;\n')
    passing = {name: held for name, held in sorted(newest.items()) if any(f'public.{table} ' in held[1] for table in TABLES)}
    os.makedirs(out)
    for suffix, text in (('up', UP_HEAD + ''.join(without(name, held[1]) for name, held in passing.items())),
                         ('down', DOWN_HEAD + ''.join(held[1] for held in passing.values()) + DOWN_TAIL)):
        with open(f'{out}/{NAME}.{suffix}.sql', 'w') as file:
            file.write(text)
    for name, held in passing.items():
        print(name, 'from', held[0])


main(*sys.argv[1:])
