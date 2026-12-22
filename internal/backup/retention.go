package backup

import (
	"path/filepath"
	"regexp"
	"sort"
)

// filesToDelete returns the archive names that should be removed so that at
// most keep archives remain for the host. Only names matching pattern are
// considered, current is never deleted, and newest names sort first because
// archive timestamps use the sortable UTC layout YYYYMMDD-HHMMSS.
func filesToDelete(files []string, current string, pattern *regexp.Regexp, keep int) []string {
	unique := make(map[string]struct{}, len(files)+1)
	for _, file := range files {
		name := filepath.Base(file)
		if pattern.MatchString(name) {
			unique[name] = struct{}{}
		}
	}
	if pattern.MatchString(current) {
		unique[current] = struct{}{}
	}

	names := make([]string, 0, len(unique))
	for name := range unique {
		names = append(names, name)
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))

	if keep < 0 {
		keep = 0
	}
	if len(names) <= keep {
		return nil
	}

	var toDelete []string
	for _, name := range names[keep:] {
		// Never delete the archive that was just uploaded, even if clock skew
		// or files from another run make it fall outside the newest keep.
		if name == current {
			continue
		}
		toDelete = append(toDelete, name)
	}
	return toDelete
}
