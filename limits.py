"""limits.py: what counts as time in a lane of searches, by dispatch://INFRA-7377/comment/be23bdea-7303-453d-91b9-de89892b337d. One rule for the choice, the oracle and the verdict."""
import json, re
def why(status, body):
    """The reason that an answer gives for being no whole one: the word of its degraded mark, or the code of its error."""
    if status == 200: m = re.search(r'"degraded":"([^"]*)"', body); return m[1] if m else None
    try: return json.loads(body).get('code')
    except Exception: return None
def timed_out(read):
    """A search that its own time ended: cut off by the client at 10 s, refused by the server as SEARCH_TIMEOUT, or answered by words alone because its meaning ran out of time."""
    s, w = str(read['status']), read.get('why'); return s == 'closed' or s == '503' and w == 'SEARCH_TIMEOUT' or s == '200' and w == 'meaning_timeout'
