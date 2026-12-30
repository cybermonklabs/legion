"""activity.py <name> <activity.tsv>: the statements and workers of a lane, twice a second, and the CPU that PostgreSQL's container used."""
import sys
name, looks = sys.argv[1], [l.rstrip('\n').split('|') for l in open(sys.argv[2])]; looks = [x for x in looks if len(x) == 7]
if not looks: print(f'NAMED {name} ACTIVITY PROVES NOTHING: {open(sys.argv[2]).read()[:200]!r}'); sys.exit(1)
at, work, workers = [float(x[0]) for x in looks], [int(x[1]) for x in looks], [int(x[2]) for x in looks]; mean = lambda h: sum(h) / len(h)
print(f'NAMED {name} ACTIVITY {len(looks)} looks in {at[-1] - at[0]:.0f} s | statements at work: mean {mean(work):.1f}, most {max(work)} | parallel workers: mean {mean(workers):.1f}, most {max(workers)}, 8 in use in {100 * mean([w >= 8 for w in workers]):.0f}% of the looks')
if not looks[0][4]: print(f'NAMED {name} CPU not readable'); sys.exit(1)
if len(sys.argv) > 3 and at[-1] - at[0] < 0.9 * int(sys.argv[3]) - 2: print(f'NAMED {name} CPU was read over {at[-1] - at[0]:.0f} of the {sys.argv[3]} s of the lane'); sys.exit(1)
used = [int(x[4]) / 1e6 for x in looks]
def most(span):
    best = 0
    for i in range(len(at)):
        j = next((k for k in range(i + 1, len(at)) if at[k] - at[i] >= span), None)
        if j is None: break
        best = max(best, (used[j] - used[i]) / (at[j] - at[i]))
    return best
peak, busy = most(1), 13.3; print(f'NAMED {name} HEADROOM: most in 1 s {peak:.1f} vCPU, with {busy} of production in its busiest hour {peak + busy:.1f}, at most 32: {"holds" if peak + busy <= 32 else "DOES NOT HOLD"}')
print(f'NAMED {name} CPU of PostgreSQL: mean {(used[-1] - used[0]) / (at[-1] - at[0]):.1f} vCPU | most in 1 s {most(1):.1f}, in 10 s {most(10):.1f}, in 60 s {most(60):.1f} | throttled {int(looks[-1][5]) - int(looks[0][5])} times, {(int(looks[-1][6]) - int(looks[0][6])) / 1e6:.2f} s')
