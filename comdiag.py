"""comdiag.py <plant5 file> <plan|run> <out>: a form of plant5.py whose comments step is taken back at its end. plan: the two inserts are only explained. run: each statement is timed, and the two inserts are explained as they run"""
import sys
src, how, out = sys.argv[1:4]; s = open(src).read(); i, j = s.index("if phase == 'comments':"), s.index("if phase == 'fill':"); body = s[i:j]
def once(a, b):
    global body
    if body.count(a) != 1: sys.exit(f'PROVES NOTHING: {a!r} stands {body.count(a)} times')
    body = body.replace(a, b)
word = 'explain ' if how == 'plan' else 'explain (analyze, buffers, settings) '
once('"insert into public.comments select', f'"{word}insert into public.comments select'); once('"""insert into public.search_text_versions', f'"""{word}insert into public.search_text_versions')
once('sql("begin", "set local session_replication_role = replica"', 'sql("\\\\timing on", "begin", "set local statement_timeout = 900000", "set local temp_file_limit = 60000000", "set local session_replication_role = replica"')
once('"commit", "vacuum analyze public.comments", "vacuum analyze public.search_text_versions"); got = next(x for x in said if x[0] == \'ADDED\'); after, _ = opened()', '"rollback"); print("\\n".join("DIAG " + " ".join(x)[:230] for x in said)); sys.exit(0)')
s = s[:i] + body + s[j:]; open(out, 'w').write(s)
