"""aggregates.py <replay.json> <mix.tsv> <ages.txt> <aggregates.sql>: the aggregates that were read from production, at the past time that the replay's row of each production age reads."""
import csv, json, sys
at = {r['n']: r['as_of'] for r in json.load(open(sys.argv[1]))}; age = {r['n']: int(r['cut_age_seconds']) for r in csv.DictReader(open(sys.argv[2]), delimiter='\t') if r['n'] in at}
cuts = [(a, at[min(age, key=lambda n: abs(age[n] - a))]) for a in (int(line.split()[0]) for line in open(sys.argv[3]))]
print(open(sys.argv[4]).read().replace('@CUTS@', ', '.join(f"({a}, '{t}'::timestamptz)" for a, t in cuts)))
