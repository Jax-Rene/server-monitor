//go:build !linux

package collector

import "errors"

func statFS(path string) (total, free, avail, inodesTotal, inodesFree uint64, err error) {
	return 0, 0, 0, 0, 0, errors.New("statfs not supported on non-linux")
}
