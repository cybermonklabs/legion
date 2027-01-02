from carry import *
T, J = D + 'pmdoc/small_text_cases_test.go', D + 'text/testdata/cases/small-texts.json'
ROW = '''    "blocks": [["code_block", "\\ufeff    CORE-1"]],
    "code": ["CORE-1"]
'''
GO = '''    "blocks": [["code_block", "\\ufeff    CORE-1"]],
    "code": ["CORE-1"],
    "go": {"why": "takes the mark for a word, which ends no paragraph", "blocks": [["paragraph", "\\ufeff    CORE-1"]]}
'''
GO = GO.replace("takes the mark for a word, which ends no paragraph", "takes the mark for the first word of a paragraph")
def places(at):
    return {T: sub(show(at, T), [('(err != nil) != c.Refused {', '(err != nil) != c.GoRefuses {'), ('c.Name, c.Text, err, c.Refused)', 'c.Name, c.Text, err, c.GoRefuses)')]),
            J: sub(show(at, J), [(ROW, GO)])}
def checks(at):
    return {J: sub(show(at, J), [(GO, ROW)])}
carry({'places': (places, 'test(dispatch): the small texts say what the Go reader answers after the seam\n\nIt takes a question with text after its options, and reads a byte order\nmark as a word.'),
       'checks': (checks, 'test(dispatch): a comment behind a byte order mark is read without the mark again')}, loop=False)
