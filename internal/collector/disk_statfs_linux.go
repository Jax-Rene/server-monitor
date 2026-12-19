//go:build linux

package collector

import "syscall"

func statFS(path string) (total, free, avail, inodesTotal, inodesFree uint64, err error) {
	var st syscall.Statfs_t
	if err = syscall.Statfs(path, &st); err != nil {
		return
	}
	bsize := uint64(st.Bsize)
	total = st.Blocks * bsize
	free = st.Bfree * bsize
	avail = st.Bavail * bsize
	inodesTotal = st.Files
	inodesFree = st.Ffree
	return
}
