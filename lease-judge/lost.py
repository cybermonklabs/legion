import re,sys
L=[l.rstrip('\n') for l in sys.stdin]; k=max((i for i,l in enumerate(L) if 'the host hears lost' in l),default=len(L)-1)
print('\n'.join(L[max(0,k-int(sys.argv[1])):k+int(sys.argv[2])]))
