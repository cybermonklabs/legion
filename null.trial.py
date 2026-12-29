"""The parent's statement with a comment before it: it must give the same rows and be no faster."""


def change(sql, cut):
    return "/* the same */ " + sql
