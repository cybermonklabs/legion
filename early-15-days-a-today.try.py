"""Today's statement at a cut 15 days before the one that each search asks for, so that many texts changed after it.

Its answer differs from the search's own on purpose. Hold it to the other file of the same number of days."""
import re
from datetime import datetime, timedelta

ROWS = [85, 31, 61, 24, 96, 104]

DAYS = 15
CUT = re.compile(r"'(\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{6})Z'::timestamptz")


def earlier(sql):
    if not CUT.search(sql):
        raise ValueError('the statement holds no cut')
    return CUT.sub(lambda at: "'" + (datetime.fromisoformat(at[1]) - timedelta(days=DAYS)).isoformat(timespec='microseconds') + "Z'::timestamptz", sql)


def change(which, sql, row):
    return earlier(sql) if which == 'words' else sql
