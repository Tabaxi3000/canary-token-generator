// ===================
// useRetryEvent.ts
// ===================

import { useMutation, useQueryClient } from '@tanstack/react-query'
import { z } from 'zod'
import { apiPost } from '../client'

const MANAGE_PATH_PREFIX = '/m/'
const MANAGE_KEY_PREFIX = ['canary', 'manage'] as const

const retryResponseSchema = z.object({ status: z.string() })

export type RetryEventResponse = z.infer<typeof retryResponseSchema>

export function useRetryEvent(manageId: string) {
  const queryClient = useQueryClient()
  return useMutation<RetryEventResponse, Error, number>({
    mutationFn: (eventId) =>
      apiPost(
        `${MANAGE_PATH_PREFIX}${encodeURIComponent(manageId)}/events/${eventId}/retry`,
        {},
        retryResponseSchema
      ),
    onSuccess: () => {
      queryClient.invalidateQueries({
        queryKey: [...MANAGE_KEY_PREFIX, manageId],
      })
    },
  })
}
