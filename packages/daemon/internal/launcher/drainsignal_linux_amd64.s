#include "textflag.h"

TEXT ·drainHandlerPC(SB),NOSPLIT,$0-8
	LEAQ drainHandler<>(SB), AX
	MOVQ AX, ret+0(FP)
	RET

TEXT ·drainRestorerPC(SB),NOSPLIT,$0-8
	LEAQ drainRestorer<>(SB), AX
	MOVQ AX, ret+0(FP)
	RET

// Linux calls with siginfo_t in SI. A user-space sender cannot send
// these kernel signal codes with a fabricated PID to another process.
TEXT drainHandler<>(SB),NOSPLIT|NOFRAME,$0
	CMPL 16(SI), $0                // si_pid
	JNE done
	MOVL 8(SI), AX                 // si_code
	CMPL AX, $0                    // SI_USER
	JEQ notify
	CMPL AX, $-6                   // SI_TKILL
	JEQ notify
	CMPL AX, $0x80                 // SI_KERNEL
	JNE done
notify:
	MOVL ·drainEventFD(SB), DI
	LEAQ ·drainEventWord(SB), SI
	MOVQ $8, DX
	MOVQ $1, AX                    // write
	SYSCALL
done:
	RET

TEXT drainRestorer<>(SB),NOSPLIT|NOFRAME,$0
	MOVQ $15, AX                   // rt_sigreturn
	SYSCALL
	UNDEF
