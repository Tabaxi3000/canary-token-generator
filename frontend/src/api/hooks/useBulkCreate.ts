// ===================
// useBulkCreate.ts
// ===================

import { useMutation } from '@tanstack/react-query'
import { apiClient } from '../client'
import type { CreateTokenInput } from '../types/token'

export type BulkCreateResult = {
  blob: Blob
  created: number
  failed: number
}

// Bulk create returns a zip (blob), not JSON, so it bypasses the envelope
// helpers and reads the per-batch counts from response headers.
export function useBulkCreate() {
  return useMutation<BulkCreateResult, Error, CreateTokenInput[]>({
    mutationFn: async (tokens) => {
      const response = await apiClient.post<Blob>(
        '/tokens/bulk',
        { tokens },
        { responseType: 'blob' }
      )
      const created = Number(response.headers['x-bulk-created'] ?? '0')
      const failed = Number(response.headers['x-bulk-failed'] ?? '0')
      return { blob: response.data, created, failed }
    },
  })
}
